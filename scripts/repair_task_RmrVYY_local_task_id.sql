-- ============================================================================
-- 仅修复 task_RmrVYYfAJV4COAJFqWlP1aIo9GbeZZbM 这一个任务的任务号
-- 本地公开任务ID: task_5CZa6F1aU3XkGWyeyQT0jiHtDaL7kX6I
-- 上游任务ID:     task_RmrVYYfAJV4COAJFqWlP1aIo9GbeZZbM
--
-- 执行前：
--   logs 222785(消费): task_id=task_5CZa...   upstream_task_id=task_Rmr...   不改
--   logs 222794(退款): task_id=task_Rmr...    upstream_task_id=task_Rmr...   任务ID改成本地ID；other.task_id也改
--   tasks 103447:      task_id=task_Rmr...    private_data.public_task_id=NULL 补上本地ID
-- 执行后：两条日志 task_id 都为 task_5CZa...，upstream_task_id 都为 task_Rmr...
-- 执行前会先把要修改的行备份到 logs_taskid_bak_RmrVYY_20261225 / tasks_taskid_bak_RmrVYY_20261225。
-- ============================================================================

SET @upstream_id := 'task_RmrVYYfAJV4COAJFqWlP1aIo9GbeZZbM';
SET @local_id := 'task_5CZa6F1aU3XkGWyeyQT0jiHtDaL7kX6I';

-- 执行前预览：应该是 2 行，只有 222794 的 task_id = @upstream_id
SELECT id, type, task_id, upstream_task_id,
       JSON_UNQUOTE(JSON_EXTRACT(other, '$.task_id')) AS other_task_id
FROM logs
WHERE upstream_task_id = @upstream_id
ORDER BY id;

-- 前置校验：该任务下应只有 1 个本地公开任务ID；结果应为 1
SELECT COUNT(DISTINCT CASE WHEN task_id <> upstream_task_id AND task_id LIKE 'task\_%' THEN task_id END) AS local_id_count
FROM logs WHERE upstream_task_id = @upstream_id;

-- 备份将被修改的旧数据（表已存在会报错，不覆盖旧备份）
CREATE TABLE logs_taskid_bak_RmrVYY_20261225 LIKE logs;
INSERT INTO logs_taskid_bak_RmrVYY_20261225
SELECT * FROM logs
WHERE upstream_task_id = @upstream_id AND task_id = @upstream_id;

CREATE TABLE tasks_taskid_bak_RmrVYY_20261225 LIKE tasks;
INSERT INTO tasks_taskid_bak_RmrVYY_20261225
SELECT * FROM tasks
WHERE task_id = @upstream_id
  AND COALESCE(JSON_UNQUOTE(JSON_EXTRACT(private_data, '$.public_task_id')), '') = '';

-- 备份行数校验：都应为 1
SELECT
    (SELECT COUNT(*) FROM logs_taskid_bak_RmrVYY_20261225) AS logs_backup,
    (SELECT COUNT(*) FROM tasks_taskid_bak_RmrVYY_20261225) AS tasks_backup;

START TRANSACTION;

-- 1) 退款行：task_id 从上游ID改回本地公开ID，同时改 other.task_id
UPDATE logs
SET other = CASE
        WHEN other IS NOT NULL AND JSON_VALID(other)
             AND JSON_UNQUOTE(JSON_EXTRACT(other, '$.task_id')) = @upstream_id
        THEN JSON_SET(other, '$.task_id', @local_id)
        ELSE other
    END,
    task_id = @local_id
WHERE upstream_task_id = @upstream_id
  AND task_id = @upstream_id;

-- 2) 任务表补本地公开ID（不改 tasks.task_id：豆包官方格式对外查询仍用上游ID）
UPDATE tasks
SET private_data = JSON_SET(
        CASE WHEN private_data IS NULL OR private_data = '' THEN '{}' ELSE private_data END,
        '$.public_task_id', @local_id)
WHERE task_id = @upstream_id
  AND COALESCE(JSON_UNQUOTE(JSON_EXTRACT(private_data, '$.public_task_id')), '') = '';

-- 执行后验证：两条 task_id 都应是 task_5CZa...，upstream_task_id 都应是 task_Rmr...
SELECT id, type, task_id, upstream_task_id,
       JSON_UNQUOTE(JSON_EXTRACT(other, '$.task_id')) AS other_task_id
FROM logs
WHERE upstream_task_id = @upstream_id
ORDER BY id;

-- 期望 public_task_id = task_5CZa...
SELECT id, task_id,
       JSON_UNQUOTE(JSON_EXTRACT(private_data, '$.public_task_id')) AS public_task_id
FROM tasks WHERE task_id = @upstream_id;

COMMIT;
-- 如果不放心，把上面的 COMMIT 改成 ROLLBACK 先跑一遍看验证结果。
-- 回滚（需要时）：
-- UPDATE logs l JOIN logs_taskid_bak_RmrVYY_20261225 b ON b.id = l.id
--   SET l.task_id = b.task_id, l.other = b.other;
-- UPDATE tasks t JOIN tasks_taskid_bak_RmrVYY_20261225 b ON b.id = t.id
--   SET t.private_data = b.private_data;
