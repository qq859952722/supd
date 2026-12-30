package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// OpenWithMigrations 仅供测试使用（仅存在于 *_test.go，生产代码走 Open）。
// 用于迁移失败/回滚测试：注入完整的迁移列表（含故意失败版本）。
func OpenWithMigrations(baseDir string, migrations []string) (*Store, error) {
	return openWithList(baseDir, migrations)
}

func testCtx() context.Context { return context.Background() }

func mustOpen(t *testing.T, baseDir string) *Store {
	t.Helper()
	s, err := Open(baseDir)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	return s
}

// waitForLastSeq 等待异步 writer 把某 Topic 推送到目标 last_seq（带超时）。
func waitForLastSeq(t *testing.T, s *Store, topicID string, target int64) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		d, err := s.GetTopic(testCtx(), topicID)
		if err == nil && d != nil && d.LastSeq >= target {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("writer did not reach last_seq=%d (topic drained too slow)", target)
}

func mustCreateOperationTopic(t *testing.T, s *Store, opID string, createdAt int64) string {
	t.Helper()
	svc := "web"
	topicID, err := s.CreateExecution(testCtx(), CreateExecutionInput{
		ExecutionID:    uuid.New().String(),
		OperationID:    opID,
		OperationLabel: opID,
		CreatedAt:      createdAt,
		Runs: []PlannedRun{
			{RunID: uuid.New().String(), Phase: "global", ServiceName: nil, ExtensionName: "g-ext", ActionID: opID},
			{RunID: uuid.New().String(), Phase: "service", ServiceName: &svc, ExtensionName: "s-ext", ActionID: opID},
		},
	})
	if err != nil {
		t.Fatalf("CreateExecution failed: %v", err)
	}
	return topicID
}

func mustAppend(t *testing.T, s *Store, topicID, level, content, sourceType string) {
	t.Helper()
	err := s.AppendNotification(testCtx(), NotificationInput{
		TopicID:    topicID,
		Level:      level,
		Content:    content,
		SourceType: sourceType,
	})
	if err != nil {
		t.Fatalf("AppendNotification failed: %v", err)
	}
}

func TestOpenCreatesDataDir(t *testing.T) {
	base := t.TempDir()
	s := mustOpen(t, base)
	defer s.Close(5 * time.Second)

	dataDir := filepath.Join(base, "data")
	info, err := os.Stat(dataDir)
	if err != nil {
		t.Fatalf("data dir not created: %v", err)
	}
	if !info.IsDir() {
		t.Fatal("data path is not a directory")
	}
	if perm := info.Mode().Perm(); perm != 0750 {
		t.Errorf("data dir mode = %o, want 750", perm)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "supd.db")); err != nil {
		t.Errorf("supd.db not created: %v", err)
	}
}

func TestMigrationVersioning(t *testing.T) {
	base := t.TempDir()
	// 首次打开：v2 生效。
	s := mustOpen(t, base)
	if v, err := currentVersion(s.db); err != nil || v != 2 {
		t.Fatalf("user_version = %d (%v), want 2", v, err)
	}
	s.Close(5 * time.Second)

	// 重复打开幂等：user_version 不变。
	s2 := mustOpen(t, base)
	if v, _ := currentVersion(s2.db); v != 2 {
		t.Fatalf("reopen user_version = %d, want 2 (idempotent)", v)
	}
	s2.Close(5 * time.Second)

	// 注入故意失败的 v3 → Open 返回 error，且 v3 部分变更不存在，v2 保留。
	bad := append(append([]string{}, migrations...), "CREATE TABLE partial_v3 (id TEXT); CREATE TABLE boom_bad (broken @@)")
	_, err := OpenWithMigrations(base, bad)
	if err == nil {
		t.Fatal("OpenWithMigrations with failing v3 should error")
	}
	if !strings.Contains(err.Error(), "v3") {
		t.Errorf("error should mention version v3, got: %v", err)
	}

	// 失败后数据库可重新打开，user_version 仍为 v2。
	s3 := mustOpen(t, base)
	// v2 的表存在。
	var n int
	if err := s3.db.QueryRow("SELECT COUNT(*) FROM notification_topic").Scan(&n); err != nil {
		t.Fatalf("v2 table missing after failed migration: %v", err)
	}
	// v3 的部分表不存在。
	qErr := s3.db.QueryRow("SELECT COUNT(*) FROM partial_v3").Scan(&n)
	if qErr == nil {
		t.Fatal("partial_v3 table exists, migration was not rolled back")
	}
	if v, _ := currentVersion(s3.db); v != 2 {
		t.Fatalf("user_version after rollback = %d, want 2", v)
	}
	s3.Close(5 * time.Second)
}

func TestWALAndSingleConnection(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	defer s.Close(5 * time.Second)

	var mode string
	if err := s.db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatalf("read journal_mode: %v", err)
	}
	if !strings.Contains(mode, "wal") {
		t.Errorf("journal_mode = %q, want wal", mode)
	}
	if got := s.db.Stats().MaxOpenConnections; got != 1 {
		t.Errorf("MaxOpenConnections = %d, want 1", got)
	}
}

func TestCreateExecutionAtomic(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	defer s.Close(5 * time.Second)

	// 全局 run 误填 service_name → 违反 CHECK → 插入失败 → 整个事务回滚。
	svc := "web"
	_, err := s.CreateExecution(testCtx(), CreateExecutionInput{
		ExecutionID:    uuid.New().String(),
		OperationID:    "op",
		OperationLabel: "op",
		CreatedAt:      nowMillis(),
		Runs: []PlannedRun{
			{RunID: uuid.New().String(), Phase: "global", ServiceName: &svc, ExtensionName: "g-ext", ActionID: "op"},
		},
	})
	if err == nil {
		t.Fatal("CreateExecution should fail on CHECK violation")
	}

	var execCount, topicCount int
	_ = s.db.QueryRow("SELECT COUNT(*) FROM operation_execution").Scan(&execCount)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM notification_topic").Scan(&topicCount)
	if execCount != 0 || topicCount != 0 {
		t.Fatalf("transaction not rolled back: executions=%d topics=%d, want 0/0", execCount, topicCount)
	}
}

func TestAppendNotificationSeq(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	defer s.Close(5 * time.Second)
	topicID := mustCreateOperationTopic(t, s, "op", nowMillis())

	const total = 300
	var wg sync.WaitGroup
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s.TryAppendNotification(NotificationInput{
				TopicID: topicID, Level: "info", Content: fmt.Sprintf("m%d", i), SourceType: SrcTypeService,
			})
		}(i)
	}
	wg.Wait()

	// tryEnqueue 是异步非阻塞的，需等待 writer 排空队列后再校验。
	waitForLastSeq(t, s, topicID, total)

	rows, err := s.db.Query("SELECT seq FROM notification WHERE topic_id=? ORDER BY seq", topicID)
	if err != nil {
		t.Fatalf("query seqs: %v", err)
	}
	defer rows.Close()
	seen := make(map[int64]struct{}, total)
	var prev int64
	for rows.Next() {
		var seq int64
		if err := rows.Scan(&seq); err != nil {
			t.Fatal(err)
		}
		if _, dup := seen[seq]; dup {
			t.Fatalf("duplicate seq %d", seq)
		}
		if prev != 0 && seq != prev+1 {
			t.Fatalf("seq gap: %d then %d", prev, seq)
		}
		seen[seq] = struct{}{}
		prev = seq
	}
	if len(seen) != total {
		t.Fatalf("got %d notifications, want %d", len(seen), total)
	}
	detail, err := s.GetTopic(testCtx(), topicID)
	if err != nil || detail == nil {
		t.Fatalf("GetTopic: %v", err)
	}
	if detail.LastSeq != total {
		t.Errorf("last_seq = %d, want %d", detail.LastSeq, total)
	}
}

func TestTopicCap500(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	defer s.Close(5 * time.Second)
	topicID := mustCreateOperationTopic(t, s, "op", nowMillis())

	const total = 501
	for i := 1; i <= total; i++ {
		mustAppend(t, s, topicID, "info", fmt.Sprintf("m%d", i), SrcTypeService)
	}

	n, err := s.GetTopic(testCtx(), topicID)
	if err != nil || n == nil {
		t.Fatalf("GetTopic: %v", err)
	}
	if n.NotificationCount != 500 {
		t.Errorf("count = %d, want 500 (oldest pruned)", n.NotificationCount)
	}
	if n.LastSeq != total {
		t.Errorf("last_seq = %d, want %d", n.LastSeq, total)
	}
	// 最旧 1 条(seq=1)被淘汰，保留 2..501。
	list, err := s.ListNotifications(testCtx(), topicID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 500 || list[0].Seq != 2 || list[499].Seq != 501 {
		t.Errorf("kept seqs wrong: len=%d first=%d last=%d", len(list), list[0].Seq, list[499].Seq)
	}
}

func TestMarkReadForwardOnly(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	defer s.Close(5 * time.Second)
	topicID := mustCreateOperationTopic(t, s, "op", nowMillis())
	mustAppend(t, s, topicID, "info", "a", SrcTypeService) // last_seq=1
	mustAppend(t, s, topicID, "info", "b", SrcTypeService) // last_seq=2

	if err := s.MarkRead(testCtx(), topicID, 2); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkRead(testCtx(), topicID, 1); err != nil {
		t.Fatal(err)
	}
	d, _ := s.GetTopic(testCtx(), topicID)
	if d.ReadSeq != 2 {
		t.Errorf("read_seq = %d, want 2 (forward only)", d.ReadSeq)
	}
	if err := s.MarkRead(testCtx(), topicID, 5); err != nil {
		t.Fatal(err)
	}
	d, _ = s.GetTopic(testCtx(), topicID)
	if d.ReadSeq != 5 {
		t.Errorf("read_seq = %d, want 5", d.ReadSeq)
	}
	if d.UnreadCount != 0 {
		t.Errorf("unread = %d, want 0", d.UnreadCount)
	}
}

// TestMarkReadToLastAtomic 验证原子推进：seq 在 writer 命令内读取（消除
// API 层 get-then-mark 与新通知落库的竞态窗口），幂等且 404 语义正确。
func TestMarkReadToLastAtomic(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	defer s.Close(5 * time.Second)
	topicID := mustCreateOperationTopic(t, s, "op", nowMillis())
	mustAppend(t, s, topicID, "info", "a", SrcTypeService) // last_seq=1
	mustAppend(t, s, topicID, "info", "b", SrcTypeService) // last_seq=2

	seq, err := s.MarkReadToLast(testCtx(), topicID)
	if err != nil {
		t.Fatal(err)
	}
	if seq != 2 {
		t.Errorf("returned seq = %d, want 2", seq)
	}
	d, _ := s.GetTopic(testCtx(), topicID)
	if d.ReadSeq != 2 || d.UnreadCount != 0 {
		t.Errorf("read_seq = %d unread = %d, want 2/0", d.ReadSeq, d.UnreadCount)
	}

	// 新通知落库后再调用：推进到新 last_seq（而非旧值）。
	mustAppend(t, s, topicID, "info", "c", SrcTypeService) // last_seq=3
	seq, err = s.MarkReadToLast(testCtx(), topicID)
	if err != nil {
		t.Fatal(err)
	}
	if seq != 3 {
		t.Errorf("returned seq = %d, want 3", seq)
	}

	// 幂等：连续调用无错误、游标不回退。
	if _, err := s.MarkReadToLast(testCtx(), topicID); err != nil {
		t.Fatal(err)
	}
	d, _ = s.GetTopic(testCtx(), topicID)
	if d.ReadSeq != 3 {
		t.Errorf("read_seq = %d, want 3 (idempotent)", d.ReadSeq)
	}

	// 不存在的 Topic → ErrTopicNotFound。
	if _, err := s.MarkReadToLast(testCtx(), "no-such-topic"); !errors.Is(err, ErrTopicNotFound) {
		t.Errorf("err = %v, want ErrTopicNotFound", err)
	}
}

func TestDeleteTopicSoft(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	defer s.Close(5 * time.Second)
	topicID := mustCreateOperationTopic(t, s, "op", nowMillis())
	mustAppend(t, s, topicID, "info", "a", SrcTypeSystem)

	if err := s.DeleteTopic(testCtx(), topicID, nowMillis()); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListTopics(testCtx(), TopicFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range list {
		if it.ID == topicID {
			t.Fatal("deleted topic still listed")
		}
	}
	if d, _ := s.GetTopic(testCtx(), topicID); d != nil {
		t.Fatal("deleted topic still returned by GetTopic")
	}
	// 软删除行仍存在（deleted_at 已置位）。
	var del sql.NullInt64
	if err := s.db.QueryRow("SELECT deleted_at FROM notification_topic WHERE id=?", topicID).Scan(&del); err != nil {
		t.Fatal(err)
	}
	if !del.Valid {
		t.Fatal("deleted_at not set on soft delete")
	}
}

func TestRetention(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	defer s.Close(5 * time.Second)

	now := nowMillis()
	old := now - 40*24*60*60*1000

	// 旧的 operation topic（kind=operation，永不因 closed 清理，仅验证独立保留）。
	oldOpTopic := mustCreateOperationTopic(t, s, "oldop", old)

	// 造超过 200 条的 execution 目录（新的关闭 topic，created_at 现在，不受 30 天影响）。
	rel := oldOpTopic
	for i := 0; i < 3; i++ {
		rel = mustCreateOperationTopic(t, s, fmt.Sprintf("fill-%d", i), now)
	}
	baseCnt, _ := countExecutions(s)
	fillAdditional(t, s, 250-baseCnt+10, now) // 确保总执行数 > 200

	execTotal, _ := countExecutions(s)
	if execTotal <= 200 {
		t.Fatalf("setup: execution total %d not > 200", execTotal)
	}

	// 关闭一个 Topic（当前时间，不应被 30 天清理）。
	closedNow := mustCreateOperationTopic(t, s, "closed-now", now)
	if err := s.CloseTopic(testCtx(), closedNow, now); err != nil {
		t.Fatal(err)
	}
	// 旧的 closed Topic（40 天前）。
	oldTopic := mustCreateOperationTopic(t, s, "old-closed", now)
	if err := s.CloseTopic(testCtx(), oldTopic, old); err != nil {
		t.Fatal(err)
	}
	mustAppend(t, s, oldTopic, "info", "old", SrcTypeSystem)
	mustAppend(t, s, closedNow, "info", "x", SrcTypeSystem)

	if err := s.RunRetention(testCtx(), now); err != nil {
		t.Fatal(err)
	}

	// 关闭时间超过 30 天的 Topic 被清理，即使创建时间较新。
	if d, _ := s.GetTopic(testCtx(), oldTopic); d != nil {
		t.Fatal("old closed topic should be deleted by retention")
	}
	// 当前关闭的 Topic 保留。
	if d, _ := s.GetTopic(testCtx(), closedNow); d == nil {
		t.Fatal("recently closed topic should be retained")
	}
	// 执行记录被截断到 200 以内。
	if total, _ := countExecutions(s); total > 200 {
		t.Errorf("executions after retention = %d, want <= 200", total)
	}
	// 删除 execution 不删关联 topic。
	if _, err := s.GetTopic(testCtx(), rel); err != nil {
		t.Errorf("topic should be independent of execution retention: %v", err)
	}
}

// TestRetentionExecution30DaysBoundary 验证操作执行 30 天保留边界（WP8GAP-10，规格 §2.15）
func TestRetentionExecution30DaysBoundary(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	defer s.Close(5 * time.Second)

	now := nowMillis()
	dayMS := int64(24 * time.Hour / time.Millisecond)

	if _, err := s.CreateExecution(testCtx(), CreateExecutionInput{
		ExecutionID: "exec-expired", OperationID: "op", OperationLabel: "op",
		CreatedAt: now - 31*dayMS,
		Runs:      []PlannedRun{{RunID: "run-expired", Phase: "global", ExtensionName: "e", ActionID: "a"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateExecution(testCtx(), CreateExecutionInput{
		ExecutionID: "exec-fresh", OperationID: "op", OperationLabel: "op",
		CreatedAt: now - 29*dayMS,
		Runs:      []PlannedRun{{RunID: "run-fresh", Phase: "global", ExtensionName: "e", ActionID: "a"}},
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.RunRetention(testCtx(), now); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.GetExecution(testCtx(), "exec-expired"); d != nil {
		t.Fatal("execution older than 30 days should be purged")
	}
	if d, _ := s.GetExecution(testCtx(), "exec-fresh"); d == nil {
		t.Fatal("execution newer than 30 days should be retained")
	}
}

// TestRetentionTopic30DaysBoundary 验证已关闭 Topic 30 天保留边界（WP8GAP-10，规格 §2.15）
func TestRetentionTopic30DaysBoundary(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	defer s.Close(5 * time.Second)

	now := nowMillis()
	dayMS := int64(24 * time.Hour / time.Millisecond)

	expiredTopic := mustCreateOperationTopic(t, s, "topic-expired", now)
	if err := s.CloseTopic(testCtx(), expiredTopic, now-31*dayMS); err != nil {
		t.Fatal(err)
	}
	freshTopic := mustCreateOperationTopic(t, s, "topic-fresh", now)
	if err := s.CloseTopic(testCtx(), freshTopic, now-29*dayMS); err != nil {
		t.Fatal(err)
	}

	if err := s.RunRetention(testCtx(), now); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.GetTopic(testCtx(), expiredTopic); d != nil {
		t.Fatal("closed topic older than 30 days should be purged")
	}
	if d, _ := s.GetTopic(testCtx(), freshTopic); d == nil {
		t.Fatal("closed topic newer than 30 days should be retained")
	}
}

// TestRetentionPruneOldestExecutions 验证容量超限时严格淘汰最老的执行记录，保留最新的执行记录。
func TestRetentionPruneOldestExecutions(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	defer s.Close(5 * time.Second)

	now := nowMillis()
	// 创建 10 个较老的执行记录（时间戳较小）
	oldIDs := make([]string, 10)
	for i := 0; i < 10; i++ {
		execID := fmt.Sprintf("old-exec-%02d", i)
		oldIDs[i] = execID
		if _, err := s.CreateExecution(testCtx(), CreateExecutionInput{
			ExecutionID: execID, OperationID: "op", OperationLabel: "op",
			CreatedAt: now - 100000 + int64(i),
			Runs:      []PlannedRun{{RunID: "run-" + execID, Phase: "global", ExtensionName: "e", ActionID: "a"}},
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 创建 200 个较新的执行记录（时间戳较大）
	newIDs := make([]string, 200)
	for i := 0; i < 200; i++ {
		execID := fmt.Sprintf("new-exec-%03d", i)
		newIDs[i] = execID
		if _, err := s.CreateExecution(testCtx(), CreateExecutionInput{
			ExecutionID: execID, OperationID: "op", OperationLabel: "op",
			CreatedAt: now - 1000 + int64(i),
			Runs:      []PlannedRun{{RunID: "run-" + execID, Phase: "global", ExtensionName: "e", ActionID: "a"}},
		}); err != nil {
			t.Fatal(err)
		}
	}

	total, _ := countExecutions(s)
	if total != 210 {
		t.Fatalf("total executions before retention = %d, want 210", total)
	}

	if err := s.RunRetention(testCtx(), now); err != nil {
		t.Fatal(err)
	}

	totalAfter, _ := countExecutions(s)
	if totalAfter != 200 {
		t.Fatalf("total executions after retention = %d, want 200", totalAfter)
	}

	// 验证最老的 10 条全部被清理
	for _, id := range oldIDs {
		if ex, _ := s.GetExecution(testCtx(), id); ex != nil {
			t.Errorf("old execution %s should be pruned by retention, but still exists", id)
		}
	}

	// 验证最新的 200 条全部被保留
	for _, id := range newIDs {
		if ex, _ := s.GetExecution(testCtx(), id); ex == nil {
			t.Errorf("new execution %s should be retained, but was pruned", id)
		}
	}
}


// 软删除超过 30 天的 Topic 由 retention 物理清理（含其通知行），防止数据无限增长。
func TestRetentionDeletedTopicPurge(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	defer s.Close(5 * time.Second)

	now := nowMillis()
	old := now - 40*24*60*60*1000

	// 旧软删 Topic（40 天前删除）：retention 后应物理清除。
	oldDeleted := mustCreateOperationTopic(t, s, "old-deleted", old)
	mustAppend(t, s, oldDeleted, "info", "n1", SrcTypeSystem)
	mustAppend(t, s, oldDeleted, "error", "n2", SrcTypeSystem)
	if err := s.DeleteTopic(testCtx(), oldDeleted, old); err != nil {
		t.Fatal(err)
	}
	// 新软删 Topic（刚删除）：retention 后保留软删状态。
	freshDeleted := mustCreateOperationTopic(t, s, "fresh-deleted", now)
	mustAppend(t, s, freshDeleted, "info", "n", SrcTypeSystem)
	if err := s.DeleteTopic(testCtx(), freshDeleted, now); err != nil {
		t.Fatal(err)
	}

	if err := s.RunRetention(testCtx(), now); err != nil {
		t.Fatal(err)
	}

	var cnt int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM notification_topic WHERE id = ?", oldDeleted).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != 0 {
		t.Fatal("old soft-deleted topic should be physically purged by retention")
	}
	var notifCnt int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM notification WHERE topic_id = ?", oldDeleted).Scan(&notifCnt); err != nil {
		t.Fatal(err)
	}
	if notifCnt != 0 {
		t.Fatal("notifications of purged topic should be removed")
	}
	if err := s.db.QueryRow("SELECT COUNT(*) FROM notification_topic WHERE id = ?", freshDeleted).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != 1 {
		t.Fatal("recently soft-deleted topic should be retained (soft state)")
	}
}

func fillAdditional(t *testing.T, s *Store, count int, ts int64) {
	t.Helper()
	for i := 0; i < count; i++ {
		if _, err := s.CreateExecution(testCtx(), CreateExecutionInput{
			ExecutionID: uuid.New().String(), OperationID: "x", OperationLabel: "x", CreatedAt: ts,
			Runs: []PlannedRun{{RunID: uuid.New().String(), Phase: "global", ExtensionName: "e", ActionID: "a"}},
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func countExecutions(s *Store) (int, error) {
	var n int
	err := s.db.QueryRow("SELECT COUNT(*) FROM operation_execution").Scan(&n)
	return n, err
}

func TestWriterBoundedQueue(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	release := make(chan struct{})
	blockRun := func(db *sql.DB) error { <-release; return nil }

	// 持续入队阻塞命令直到队列满（writer 取走首命令后立即阻塞，释放一个槽位，故需多入队若干）。
	filled := false
	for i := 0; ; i++ {
		if !s.writer.tryEnqueue(&command{run: blockRun}) {
			filled = true
			break
		}
		if i > writerQueueCapacity+8 {
			t.Fatal("queue never reached capacity")
		}
	}
	if !filled {
		t.Fatal("queue never reported full")
	}
	// 队列满后继续非阻塞入队 → false 且丢弃计数递增。
	if s.writer.tryEnqueue(&command{run: blockRun}) {
		t.Fatal("queue should be full, tryEnqueue must return false")
	}
	if s.writer.droppedCount() == 0 {
		t.Fatal("dropped count not incremented")
	}
	close(release) // 让 writer 排空
	s.Close(5 * time.Second)
}

func TestOrderedCloseVsNotify(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	defer s.Close(5 * time.Second)
	topicID := mustCreateOperationTopic(t, s, "op", nowMillis())

	const total = 100
	for i := 0; i < total; i++ {
		if !s.TryAppendNotification(NotificationInput{TopicID: topicID, Level: "info", Content: "m", SourceType: SrcTypeService}) {
			t.Fatal("notify dropped unexpectedly")
		}
	}
	// 关闭命令作为普通命令排队，先到的通知先执行。
	if err := s.CloseTopic(testCtx(), topicID, nowMillis()); err != nil {
		t.Fatal(err)
	}

	d, err := s.GetTopic(testCtx(), topicID)
	if err != nil || d == nil {
		t.Fatalf("GetTopic: %v", err)
	}
	if d.ClosedAt == nil {
		t.Fatal("topic should be closed after close command processed")
	}
	if d.NotificationCount != total || d.LastSeq != total {
		t.Errorf("after close: count=%d last_seq=%d, want %d/%d", d.NotificationCount, d.LastSeq, total, total)
	}
}

func TestRestartInterruptRecovery(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	defer s.Close(5 * time.Second)
	_ = mustCreateOperationTopic(t, s, "op", nowMillis()) // run state pending

	unfinished, err := s.ListUnfinishedExecutions(testCtx())
	if err != nil {
		t.Fatal(err)
	}
	if len(unfinished) != 1 {
		t.Fatalf("unfinished executions = %d, want 1", len(unfinished))
	}
	execID := unfinished[0].ID

	// 重启：加入一个已完成的 execution（不应被中断）。
	doneID := uuid.New().String()
	if _, err := s.CreateExecution(testCtx(), CreateExecutionInput{
		ExecutionID: doneID, OperationID: "done", OperationLabel: "done", CreatedAt: nowMillis(),
		Runs: []PlannedRun{{RunID: uuid.New().String(), Phase: "global", ExtensionName: "e", ActionID: "a"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishExecution(testCtx(), doneID, nowMillis()); err != nil {
		t.Fatal(err)
	}

	// 模拟重启流程：对每条未完成 execution 执行 InterruptExecution。
	unfinished2, _ := s.ListUnfinishedExecutions(testCtx())
	for _, e := range unfinished2 {
		if err := s.InterruptExecution(testCtx(), e.ID, nowMillis()); err != nil {
			t.Fatal(err)
		}
	}

	det, err := s.GetExecution(testCtx(), execID)
	if err != nil {
		t.Fatal(err)
	}
	if det.InterruptedAt == nil {
		t.Fatal("execution should be marked interrupted")
	}
	// run 状态保留原值（pending 不变）。
	for _, r := range det.Runs {
		if r.State != StatePending {
			t.Errorf("run %s state = %s, want pending preserved", r.RunID, r.State)
		}
	}
	// 已完成的 execution 不受影响。
	if det2, _ := s.GetExecution(testCtx(), doneID); det2.InterruptedAt != nil {
		t.Error("finished execution should not be marked interrupted")
	}
}

func TestStoreErrorObservable(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	topicID := mustCreateOperationTopic(t, s, "op", nowMillis())

	// 强制写失败：关闭底层连接。
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < consecutiveFailThreshold; i++ {
		_ = s.AppendNotification(testCtx(), NotificationInput{TopicID: topicID, Level: "info", Content: "x", SourceType: SrcTypeSystem})
	}
	if se := s.StoreError(); se == nil || se.Code != "store_unavailable" {
		t.Fatalf("StoreError = %+v, want store_unavailable", se)
	}
}

func TestListTopicsOrdering(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	defer s.Close(5 * time.Second)

	base := time.Now().Add(-1 * time.Minute).UnixMilli()
	// 无通知的 Topic：先建（created_at 更早），应排在最后（无通知用 topic.created_at）。
	noNotify := mustCreateOperationTopic(t, s, "opEmpty", base-1000)
	// topicA/topicC：各自追加通知，topicC 先完成，A 最后追加（最近活动最晚）。
	topicA := mustCreateOperationTopic(t, s, "opA", base)
	time.Sleep(5 * time.Millisecond)
	topicC := mustCreateOperationTopic(t, s, "opC", base+50)
	time.Sleep(5 * time.Millisecond)
	mustAppend(t, s, topicC, "info", "C1", SrcTypeService)
	mustAppend(t, s, topicC, "info", "C2", SrcTypeService)
	time.Sleep(5 * time.Millisecond)
	mustAppend(t, s, topicA, "info", "A-latest", SrcTypeService) // A 最近通知最晚

	list, err := s.ListTopics(testCtx(), TopicFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("got %d topics, want 3", len(list))
	}
	// A 的最近通知最晚 → first；C 次之；无通知的 opEmpty（created_at 最早）→ last。
	if list[0].ID != topicA {
		t.Errorf("first topic = %s, want A", list[0].ID)
	}
	if list[len(list)-1].ID != noNotify {
		t.Errorf("last topic = %s, want no-notify opEmpty", list[len(list)-1].ID)
	}
}

// TestUUIDv7PrimaryKeys 验证持久化主键（operation topic/notification/默认 Topic）为 UUIDv7
// （设计稿 §七.2：id TEXT PRIMARY KEY -- UUIDv7）。
func TestUUIDv7PrimaryKeys(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	defer s.Close(5 * time.Second)

	execID := uuid.Must(uuid.NewV7()).String()
	topicID, err := s.CreateExecution(testCtx(), CreateExecutionInput{
		ExecutionID:    execID,
		OperationID:    "op",
		OperationLabel: "op",
		CreatedAt:      nowMillis(),
		Runs: []PlannedRun{
			{RunID: uuid.New().String(), Phase: "global", ExtensionName: "g-ext", ActionID: "op"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if v := uuid.MustParse(topicID).Version(); v != 7 {
		t.Errorf("operation topic id version = %d, want 7", v)
	}
	if v := uuid.MustParse(execID).Version(); v != 7 {
		t.Errorf("execution id version = %d, want 7", v)
	}

	// 追加一条通知（同步，等待落库），断言 notification.id 为 v7。
	if err := s.AppendNotification(testCtx(), NotificationInput{
		TopicID: topicID, Level: "info", Content: "hello", SourceType: SrcTypeService,
	}); err != nil {
		t.Fatal(err)
	}
	var notifID string
	if err := s.db.QueryRow(`SELECT id FROM notification LIMIT 1`).Scan(&notifID); err != nil {
		t.Fatal(err)
	}
	if v := uuid.MustParse(notifID).Version(); v != 7 {
		t.Errorf("notification id version = %d, want 7", v)
	}

	// 默认 Topic（服务）首次创建 id 为 v7（异步入队，轮询等待落库）。
	svc := "svc-a"
	if !s.TryAppendToDefaultTopic(TopicKindService, "svc-a", NotificationInput{
		Level: "info", Content: "x", SourceType: SrcTypeService, ServiceName: &svc,
	}) {
		t.Fatal("TryAppendToDefaultTopic returned false")
	}
	var defTopicID string
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := s.db.QueryRow(`SELECT id FROM notification_topic WHERE kind='service' AND source_name='svc-a'`).Scan(&defTopicID)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("default topic not persisted in time: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if v := uuid.MustParse(defTopicID).Version(); v != 7 {
		t.Errorf("default topic id version = %d, want 7", v)
	}
}

func TestStore_ExpectedBusinessErrorsDoNotTripStoreUnavailable(t *testing.T) {
	t.Run("mark_read_nonexistent_topic", func(t *testing.T) {
		s := mustOpen(t, t.TempDir())
		defer s.Close(5 * time.Second)

		seqBefore := s.GlobalSeq()
		for i := 0; i < consecutiveFailThreshold+5; i++ {
			_, err := s.MarkReadToLast(testCtx(), "nonexistent-topic")
			if !errors.Is(err, ErrTopicNotFound) {
				t.Fatalf("iter %d: err = %v, want ErrTopicNotFound", i, err)
			}
		}
		if se := s.StoreError(); se != nil {
			t.Fatalf("StoreError = %+v, want nil after nonexistent topic MarkReadToLast", se)
		}
		if got := s.GlobalSeq(); got != seqBefore {
			t.Fatalf("GlobalSeq = %d, want unchanged %d", got, seqBefore)
		}
	})

	t.Run("mark_read_soft_deleted_topic", func(t *testing.T) {
		s := mustOpen(t, t.TempDir())
		defer s.Close(5 * time.Second)

		topicID := mustCreateOperationTopic(t, s, "op-soft-del", nowMillis())
		if err := s.DeleteTopic(testCtx(), topicID, nowMillis()); err != nil {
			t.Fatalf("DeleteTopic failed: %v", err)
		}
		seqBefore := s.GlobalSeq()
		for i := 0; i < consecutiveFailThreshold+5; i++ {
			_, err := s.MarkReadToLast(testCtx(), topicID)
			if !errors.Is(err, ErrTopicNotFound) {
				t.Fatalf("iter %d: err = %v, want ErrTopicNotFound", i, err)
			}
		}
		if se := s.StoreError(); se != nil {
			t.Fatalf("StoreError = %+v, want nil after soft-deleted topic MarkReadToLast", se)
		}
		if got := s.GlobalSeq(); got != seqBefore {
			t.Fatalf("GlobalSeq = %d, want unchanged %d", got, seqBefore)
		}
	})

	t.Run("append_notification_missing_topic", func(t *testing.T) {
		s := mustOpen(t, t.TempDir())
		defer s.Close(5 * time.Second)

		seqBefore := s.GlobalSeq()
		for i := 0; i < consecutiveFailThreshold+5; i++ {
			err := s.AppendNotification(testCtx(), NotificationInput{
				TopicID:    "missing",
				Level:      "info",
				Content:    "x",
				SourceType: SrcTypeSystem,
			})
			if !errors.Is(err, ErrTopicNotFound) {
				t.Fatalf("iter %d: err = %v, want ErrTopicNotFound", i, err)
			}
		}
		if se := s.StoreError(); se != nil {
			t.Fatalf("StoreError = %+v, want nil after missing topic AppendNotification", se)
		}
		if got := s.GlobalSeq(); got != seqBefore {
			t.Fatalf("GlobalSeq = %d, want unchanged %d", got, seqBefore)
		}
	})

	t.Run("update_run_state_missing_run", func(t *testing.T) {
		s := mustOpen(t, t.TempDir())
		defer s.Close(5 * time.Second)

		seqBefore := s.GlobalSeq()
		for i := 0; i < consecutiveFailThreshold+5; i++ {
			err := s.UpdateRunState(testCtx(), "missing-run", StateRunning, nil, nil)
			if !errors.Is(err, errRunNotFound) {
				t.Fatalf("iter %d: err = %v, want errRunNotFound", i, err)
			}
		}
		if se := s.StoreError(); se != nil {
			t.Fatalf("StoreError = %+v, want nil after missing run UpdateRunState", se)
		}
		if got := s.GlobalSeq(); got != seqBefore {
			t.Fatalf("GlobalSeq = %d, want unchanged %d", got, seqBefore)
		}
	})

	t.Run("business_error_does_not_clear_real_store_error", func(t *testing.T) {
		s := mustOpen(t, t.TempDir())
		defer s.Close(5 * time.Second)

		topicID := mustCreateOperationTopic(t, s, "op-real-err", nowMillis())
		for i := 0; i < consecutiveFailThreshold; i++ {
			err := s.AppendNotification(testCtx(), NotificationInput{
				TopicID:    topicID,
				Level:      "invalid-level",
				Content:    "bad",
				SourceType: SrcTypeSystem,
			})
			if err == nil {
				t.Fatalf("iter %d: expected SQLite CHECK constraint error, got nil", i)
			}
			if errors.Is(err, ErrTopicNotFound) {
				t.Fatalf("iter %d: unexpected ErrTopicNotFound: %v", i, err)
			}
		}
		if se := s.StoreError(); se == nil || se.Code != "store_unavailable" {
			t.Fatalf("StoreError = %+v, want store_unavailable", se)
		}

		// 预期业务错不得误清除真实存储故障态。
		if _, err := s.MarkReadToLast(testCtx(), "nonexistent"); !errors.Is(err, ErrTopicNotFound) {
			t.Fatalf("MarkReadToLast err = %v, want ErrTopicNotFound", err)
		}
		if se := s.StoreError(); se == nil || se.Code != "store_unavailable" {
			t.Fatalf("StoreError = %+v, want store_unavailable preserved after business error", se)
		}

		// 真实写入成功后恢复正常态。
		if err := s.AppendNotification(testCtx(), NotificationInput{
			TopicID:    topicID,
			Level:      "info",
			Content:    "recover",
			SourceType: SrcTypeSystem,
		}); err != nil {
			t.Fatalf("recovery AppendNotification failed: %v", err)
		}
		if se := s.StoreError(); se != nil {
			t.Fatalf("StoreError = %+v, want nil after recovery write", se)
		}
	})

	t.Run("business_error_does_not_reset_prior_failure_count", func(t *testing.T) {
		s := mustOpen(t, t.TempDir())
		defer s.Close(5 * time.Second)

		topicID := mustCreateOperationTopic(t, s, "op-prior-fail", nowMillis())
		for i := 0; i < consecutiveFailThreshold-1; i++ {
			err := s.AppendNotification(testCtx(), NotificationInput{
				TopicID:    topicID,
				Level:      "invalid-level",
				Content:    "bad",
				SourceType: SrcTypeSystem,
			})
			if err == nil || errors.Is(err, ErrTopicNotFound) {
				t.Fatalf("iter %d: expected SQLite CHECK error, got %v", i, err)
			}
		}
		if se := s.StoreError(); se != nil {
			t.Fatalf("StoreError = %+v, want nil at %d failures", se, consecutiveFailThreshold-1)
		}

		// 插入多次预期业务错误：既不提前触发熔断，也不应清零已有失败计数。
		for i := 0; i < consecutiveFailThreshold+5; i++ {
			if _, err := s.MarkReadToLast(testCtx(), "nonexistent"); !errors.Is(err, ErrTopicNotFound) {
				t.Fatalf("iter %d: err = %v, want ErrTopicNotFound", i, err)
			}
		}
		if se := s.StoreError(); se != nil {
			t.Fatalf("StoreError = %+v, want nil after interleaved ErrTopicNotFound", se)
		}

		// 再出现 1 次真实 DB 错误（累计满阈值）立即置位 store_unavailable。
		err := s.AppendNotification(testCtx(), NotificationInput{
			TopicID:    topicID,
			Level:      "invalid-level",
			Content:    "bad-final",
			SourceType: SrcTypeSystem,
		})
		if err == nil || errors.Is(err, ErrTopicNotFound) {
			t.Fatalf("final bad write: expected SQLite CHECK error, got %v", err)
		}
		if se := s.StoreError(); se == nil || se.Code != "store_unavailable" {
			t.Fatalf("StoreError = %+v, want store_unavailable on threshold failure", se)
		}
	})

	t.Run("try_append_notification_missing_topic_async", func(t *testing.T) {
		s := mustOpen(t, t.TempDir())
		defer s.Close(5 * time.Second)

		seqBefore := s.GlobalSeq()
		for i := 0; i < consecutiveFailThreshold+5; i++ {
			if ok := s.TryAppendNotification(NotificationInput{
				TopicID:    "missing-async",
				Level:      "info",
				Content:    "x",
				SourceType: SrcTypeSystem,
			}); !ok {
				t.Fatalf("iter %d: TryAppendNotification returned false", i)
			}
		}
		// 同步提交一条业务错误作为单 writer 队列屏障，确保上述异步命令均已执行完毕。
		if _, err := s.MarkReadToLast(testCtx(), "missing-async"); !errors.Is(err, ErrTopicNotFound) {
			t.Fatalf("barrier MarkReadToLast err = %v, want ErrTopicNotFound", err)
		}
		if se := s.StoreError(); se != nil {
			t.Fatalf("StoreError = %+v, want nil after async missing-topic TryAppendNotification", se)
		}
		if got := s.GlobalSeq(); got != seqBefore {
			t.Fatalf("GlobalSeq = %d, want unchanged %d", got, seqBefore)
		}
	})
}

func TestStore_TryAppendToOperationTopic_LateDropDoesNotBumpSeqOrClearStoreError(t *testing.T) {
	createExec := func(t *testing.T, s *Store, execID string) string {
		t.Helper()
		topicID, err := s.CreateExecution(testCtx(), CreateExecutionInput{
			ExecutionID:    execID,
			OperationID:    "op-test",
			OperationLabel: "op-test",
			CreatedAt:      nowMillis(),
		})
		if err != nil {
			t.Fatalf("CreateExecution(%s) failed: %v", execID, err)
		}
		return topicID
	}
	waitBarrier := func(t *testing.T, s *Store) {
		t.Helper()
		if _, err := s.MarkReadToLast(testCtx(), "barrier-missing-topic"); !errors.Is(err, ErrTopicNotFound) {
			t.Fatalf("barrier MarkReadToLast err = %v, want ErrTopicNotFound", err)
		}
	}

	t.Run("closed_topic_does_not_bump_seq_or_wake_waiter", func(t *testing.T) {
		s := mustOpen(t, t.TempDir())
		defer s.Close(5 * time.Second)

		topicID := createExec(t, s, "exec-closed-late")
		if err := s.CloseTopic(testCtx(), topicID, nowMillis()); err != nil {
			t.Fatalf("CloseTopic failed: %v", err)
		}

		seqBefore := s.GlobalSeq()
		waitCtx, cancelWait := context.WithTimeout(testCtx(), 150*time.Millisecond)
		defer cancelWait()
		waitCh := s.WaitForGlobalChange(waitCtx, seqBefore)

		lateCh := make(chan struct{}, 1)
		ok := s.TryAppendToOperationTopic("exec-closed-late", NotificationInput{
			Level:      "info",
			Content:    "late msg",
			SourceType: SrcTypeSystem,
		}, func() {
			lateCh <- struct{}{}
		})
		if !ok {
			t.Fatal("TryAppendToOperationTopic returned false")
		}
		select {
		case <-lateCh:
		case <-time.After(2 * time.Second):
			t.Fatal("onLate callback was not invoked")
		}
		// 单 writer 屏障，确保 writer.execute 完整结束（含 post-run seq/error 更新）
		waitBarrier(t, s)

		if got := s.GlobalSeq(); got != seqBefore {
			t.Fatalf("GlobalSeq = %d, want unchanged %d after late drop on closed topic", got, seqBefore)
		}
		select {
		case <-waitCh:
			if waitCtx.Err() == nil {
				t.Fatal("WaitForGlobalChange woke up despite late notification being dropped")
			}
		case <-time.After(40 * time.Millisecond):
		}
	})

	t.Run("missing_topic_does_not_bump_seq_or_trip_store_unavailable", func(t *testing.T) {
		s := mustOpen(t, t.TempDir())
		defer s.Close(5 * time.Second)

		seqBefore := s.GlobalSeq()
		const n = consecutiveFailThreshold + 5
		lateCh := make(chan struct{}, n)
		for i := 0; i < n; i++ {
			if ok := s.TryAppendToOperationTopic("nonexistent-exec", NotificationInput{
				Level:      "info",
				Content:    "late missing",
				SourceType: SrcTypeSystem,
			}, func() {
				lateCh <- struct{}{}
			}); !ok {
				t.Fatalf("iter %d: TryAppendToOperationTopic returned false", i)
			}
		}
		for i := 0; i < n; i++ {
			select {
			case <-lateCh:
			case <-time.After(2 * time.Second):
				t.Fatalf("only received %d/%d onLate callbacks", i, n)
			}
		}
		waitBarrier(t, s)

		if got := s.GlobalSeq(); got != seqBefore {
			t.Fatalf("GlobalSeq = %d, want unchanged %d", got, seqBefore)
		}
		if se := s.StoreError(); se != nil {
			t.Fatalf("StoreError = %+v, want nil after nonexistent topic late drops", se)
		}
	})

	t.Run("late_drop_does_not_clear_real_store_unavailable", func(t *testing.T) {
		s := mustOpen(t, t.TempDir())
		defer s.Close(5 * time.Second)

		openTopicID := createExec(t, s, "exec-open-err")
		closedTopicID := createExec(t, s, "exec-closed-err")
		if err := s.CloseTopic(testCtx(), closedTopicID, nowMillis()); err != nil {
			t.Fatalf("CloseTopic failed: %v", err)
		}

		for i := 0; i < consecutiveFailThreshold; i++ {
			err := s.AppendNotification(testCtx(), NotificationInput{
				TopicID:    openTopicID,
				Level:      "invalid-level",
				Content:    "bad",
				SourceType: SrcTypeSystem,
			})
			if err == nil {
				t.Fatalf("iter %d: expected SQLite CHECK error", i)
			}
		}
		if se := s.StoreError(); se == nil || se.Code != "store_unavailable" {
			t.Fatalf("StoreError = %+v, want store_unavailable", se)
		}

		lateCh := make(chan struct{}, 1)
		if ok := s.TryAppendToOperationTopic("exec-closed-err", NotificationInput{
			Level:      "info",
			Content:    "late while degraded",
			SourceType: SrcTypeSystem,
		}, func() {
			lateCh <- struct{}{}
		}); !ok {
			t.Fatal("TryAppendToOperationTopic returned false")
		}
		select {
		case <-lateCh:
		case <-time.After(2 * time.Second):
			t.Fatal("onLate not called")
		}
		waitBarrier(t, s)

		if se := s.StoreError(); se == nil || se.Code != "store_unavailable" {
			t.Fatalf("StoreError = %+v, want store_unavailable preserved after late drop", se)
		}
	})

	t.Run("open_topic_normal_write_bumps_seq_wakes_waiter_and_clears_store_error", func(t *testing.T) {
		s := mustOpen(t, t.TempDir())
		defer s.Close(5 * time.Second)

		openTopicID := createExec(t, s, "exec-open-ok")
		for i := 0; i < consecutiveFailThreshold; i++ {
			if err := s.AppendNotification(testCtx(), NotificationInput{
				TopicID:    openTopicID,
				Level:      "invalid-level",
				Content:    "bad",
				SourceType: SrcTypeSystem,
			}); err == nil {
				t.Fatalf("iter %d: expected SQLite CHECK error", i)
			}
		}
		if se := s.StoreError(); se == nil || se.Code != "store_unavailable" {
			t.Fatalf("StoreError = %+v, want store_unavailable", se)
		}

		seqBefore := s.GlobalSeq()
		waitCtx, cancelWait := context.WithTimeout(testCtx(), 2*time.Second)
		defer cancelWait()
		waitCh := s.WaitForGlobalChange(waitCtx, seqBefore)

		lateCalled := false
		if ok := s.TryAppendToOperationTopic("exec-open-ok", NotificationInput{
			Level:      "info",
			Content:    "normal recovery write",
			SourceType: SrcTypeSystem,
		}, func() {
			lateCalled = true
		}); !ok {
			t.Fatal("TryAppendToOperationTopic returned false")
		}

		select {
		case <-waitCh:
			if waitCtx.Err() != nil {
				t.Fatalf("WaitForGlobalChange timed out: %v", waitCtx.Err())
			}
		case <-time.After(2 * time.Second):
			t.Fatal("WaitForGlobalChange did not wake up on normal write")
		}
		if lateCalled {
			t.Fatal("onLate must not be called for open topic")
		}
		if got := s.GlobalSeq(); got != seqBefore+1 {
			t.Fatalf("GlobalSeq = %d, want %d", got, seqBefore+1)
		}
		// recordSuccess 必须发生在 signalChange 之前，唤醒当下即可见恢复态
		if se := s.StoreError(); se != nil {
			t.Fatalf("StoreError = %+v, want nil immediately upon wakeup after normal write", se)
		}
	})
}
