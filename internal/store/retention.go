package store

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"
)

// 保留策略硬编码数值（设计稿 §七.6，不新增配置字段）。
const (
	retentionDays                    = 30
	executionMaxRows                 = 200
	retentionInterval                = 10 * time.Minute
	maxNotificationsPerTopicFallback = maxNotificationsPerTopic
)

// RunRetention 在 writer 事务内执行保留清理：
//   - 删 30 天前 closed 的 Topic 及其 notification；
//   - execution >200 条或 >30 天：删最旧 execution 及其 operation_run（不删关联 topic）；
//   - 单 Topic >500 条淘汰最旧（兜底）。
func (s *Store) RunRetention(ctx context.Context, now int64) error {
	var deleted bool
	cmd := newNotBumpCommand(func(db *sql.DB) error {
		var err error
		deleted, err = runRetentionTx(db, now)
		return err
	})
	if err := s.writer.submit(ctx, cmd); err != nil {
		return err
	}
	// EX-WP2-03: 仅在实际删除了记录时推进全局序列并唤醒长轮询，避免空跑唤醒。
	if deleted {
		s.seq.Add(1)
		s.signalChange()
	}
	return nil
}

func newNotBumpCommand(run func(db *sql.DB) error) *command {
	return &command{run: run, result: make(chan error, 1), bumpSeq: false}
}

func runRetentionTx(db *sql.DB, now int64) (bool, error) {
	tx, err := db.Begin()
	if err != nil {
		return false, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = tx.Rollback()
		}
	}()

	cutoff := now - retentionDays*24*60*60*1000
	deleted := false

	// 0) 软删除超过 30 天的 Topic 物理清理：软删后 UI 不可见且无保留价值，
	//    若不清理则 topic/notification 行永久滞留导致数据库无限增长。
	if res, err := tx.Exec(
		`DELETE FROM notification WHERE topic_id IN (
		   SELECT id FROM notification_topic WHERE deleted_at IS NOT NULL AND deleted_at < ?
		 )`, cutoff); err != nil {
		return false, fmt.Errorf("retention delete notifications for deleted topics: %w", err)
	} else if n, _ := res.RowsAffected(); n > 0 {
		deleted = true
	}
	if res, err := tx.Exec(
		`DELETE FROM notification_topic WHERE deleted_at IS NOT NULL AND deleted_at < ?`, cutoff); err != nil {
		return false, fmt.Errorf("retention delete deleted topics: %w", err)
	} else if n, _ := res.RowsAffected(); n > 0 {
		deleted = true
	}

	// 1) 关闭超过 30 天的 Topic 及其通知；长期存在的默认 Topic 不因创建时间过旧而清理。
	if res, err := tx.Exec(
		`DELETE FROM notification WHERE topic_id IN (
		   SELECT id FROM notification_topic WHERE closed_at IS NOT NULL AND closed_at < ? AND deleted_at IS NULL
		 )`, cutoff); err != nil {
		return false, fmt.Errorf("retention delete notifications for closed topics: %w", err)
	} else if n, _ := res.RowsAffected(); n > 0 {
		deleted = true
	}
	if res, err := tx.Exec(
		`DELETE FROM notification_topic WHERE closed_at IS NOT NULL AND closed_at < ? AND deleted_at IS NULL`, cutoff); err != nil {
		return false, fmt.Errorf("retention delete closed topics: %w", err)
	} else if n, _ := res.RowsAffected(); n > 0 {
		deleted = true
	}

	// 2) execution 保留：>30 天，或 >200 条时删最旧（连带 operation_run）。
	if exDel, err := pruneExecutions(tx, cutoff); err != nil {
		return false, err
	} else if exDel {
		deleted = true
	}

	// 3) 单 Topic 超 500 条淘汰最旧（兜底，与追加路径内联逻辑一致）。
	if ovDel, err := pruneAllTopicOverflows(tx); err != nil {
		return false, err
	} else if ovDel {
		deleted = true
	}

	if err := tx.Commit(); err != nil {
		ok = false
		return false, err
	}
	ok = true
	return deleted, nil
}

// pruneExecutions 删除超期/超量的 execution 及其 operation_run。
// 必须按 created_at DESC 排序（最新在前、最老在后），如此 i >= executionMaxRows
// 精确指向超出上限的最老执行记录，同时 r.createdAt < cutoff 清理超过 30 天的老记录。
func pruneExecutions(tx *sql.Tx, cutoff int64) (bool, error) {
	rows, err := tx.Query(`SELECT id, created_at FROM operation_execution ORDER BY created_at DESC, id`)
	if err != nil {
		return false, err
	}
	type exRow struct {
		id        string
		createdAt int64
	}
	var all []exRow
	for rows.Next() {
		var r exRow
		if err := rows.Scan(&r.id, &r.createdAt); err != nil {
			rows.Close()
			return false, err
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	rows.Close()

	var toDelete []string
	for i, r := range all {
		if r.createdAt < cutoff || i >= executionMaxRows {
			toDelete = append(toDelete, r.id)
		}
	}
	if len(toDelete) == 0 {
		return false, nil
	}
	ids := make([]any, 0, len(toDelete)+len(toDelete))
	placeholders := ""
	for i, id := range toDelete {
		if i > 0 {
			placeholders += ","
		}
		placeholders += "?"
		ids = append(ids, id)
	}
	if _, err := tx.Exec(`DELETE FROM operation_run WHERE execution_id IN (`+placeholders+`)`, ids...); err != nil {
		return false, fmt.Errorf("retention delete runs: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM operation_execution WHERE id IN (`+placeholders+`)`, ids...); err != nil {
		return false, fmt.Errorf("retention delete executions: %w", err)
	}
	return true, nil
}

// pruneAllTopicOverflows 对所有超过 500 条的 Topic 淘汰最旧通知。
func pruneAllTopicOverflows(tx *sql.Tx) (bool, error) {
	rows, err := tx.Query(
		`SELECT topic_id FROM notification GROUP BY topic_id HAVING COUNT(*) > ? ORDER BY topic_id`,
		maxNotificationsPerTopicFallback)
	if err != nil {
		return false, err
	}
	var overs []string
	for rows.Next() {
		var topicID string
		if err := rows.Scan(&topicID); err != nil {
			rows.Close()
			return false, err
		}
		overs = append(overs, topicID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	rows.Close()

	for _, topicID := range overs {
		if err := pruneTopicNotifications(tx, topicID, maxNotificationsPerTopicFallback); err != nil {
			return false, fmt.Errorf("retention prune topic %s: %w", topicID, err)
		}
	}
	return len(overs) > 0, nil
}

// StartRetentionLoop 启动保留清理：启动时立即执行一次 + 每 10 分钟定时执行。
// ctx 取消后停止。本节点提供启动接口，由接入方（06-8 / 运行装配处）触发；
// 定时器硬编码 10 分钟（不新增配置字段）。
func (s *Store) StartRetentionLoop(ctx context.Context) {
	go s.retentionLoop(ctx)
}

func (s *Store) retentionLoop(ctx context.Context) {
	// 启动时立即执行一次。
	if err := s.RunRetention(ctx, nowMillis()); err != nil {
		slog.Warn("retention cleanup failed", "error", err)
	}
	ticker := time.NewTicker(retentionInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.RunRetention(ctx, nowMillis()); err != nil {
				slog.Warn("retention cleanup failed", "error", err)
			}
		}
	}
}
