-- 一次性历史数据修复（MySQL，生产库 new-api）：
-- 修复「统一任务号」相关改动留下的混合任务号日志，把误写成上游任务ID的 task_id 改回本地公开任务ID（task_xxxx）。
-- 背景：官方豆包格式的旧消费日志 task_id=本地公开ID，退款/差额日志 task_id=上游ID。
-- 修复后同一 upstream_task_id 下所有日志的 task_id 均为本地公开任务ID。
-- 用法：先在从库/只读环境预览；确认后在有 UPDATE 权限的会话中执行全文。

CREATE TEMPORARY TABLE tmp_local_task_id_map AS
SELECT
    upstream_task_id AS upstream_id,
    MIN(CASE WHEN task_id LIKE 'task\_%' AND task_id <> upstream_task_id THEN task_id END) AS local_id
FROM logs
WHERE upstream_task_id <> ''
GROUP BY upstream_task_id
HAVING COUNT(DISTINCT task_id) > 1
   AND COUNT(DISTINCT CASE WHEN task_id LIKE 'task\_%' AND task_id <> upstream_task_id THEN task_id END) = 1;

-- 预览：2026-12-25 13:05 检查为 groups=20827、logs_to_update=20827（以实际结果为准）
SELECT COUNT(*) AS groups,
       (SELECT COUNT(*) FROM logs l JOIN tmp_local_task_id_map m
          ON l.upstream_task_id = m.upstream_id AND l.task_id = m.upstream_id) AS logs_to_update
FROM tmp_local_task_id_map;

-- 本次样例（id 222794 退款、222785 消费）在修复后的预期：
--   222794: task_id=task_5CZa...  upstream_task_id=task_Rmr...  other.task_id=task_5CZa...
--   222785: task_id=task_5CZa...  upstream_task_id=task_Rmr...
-- SELECT id, task_id, upstream_task_id, JSON_UNQUOTE(JSON_EXTRACT(other, '$.task_id'))
-- FROM logs WHERE id IN (222785, 222794);

START TRANSACTION;

UPDATE logs l
JOIN tmp_local_task_id_map m ON m.upstream_id = l.upstream_task_id
SET l.other = CASE
        WHEN l.other IS NOT NULL AND JSON_VALID(l.other)
             AND JSON_UNQUOTE(JSON_EXTRACT(l.other, '$.task_id')) = m.upstream_id
        THEN JSON_SET(l.other, '$.task_id', m.local_id)
        ELSE l.other
    END,
    l.task_id = m.local_id
WHERE l.task_id = m.upstream_id;

UPDATE tasks t
JOIN tmp_local_task_id_map m
  ON t.task_id = m.upstream_id
  OR JSON_UNQUOTE(JSON_EXTRACT(t.private_data, '$.upstream_task_id')) = m.upstream_id
SET t.private_data = JSON_SET(
        CASE WHEN t.private_data IS NULL OR t.private_data = '' THEN '{}' ELSE t.private_data END,
        '$.public_task_id', m.local_id)
WHERE COALESCE(JSON_UNQUOTE(JSON_EXTRACT(t.private_data, '$.public_task_id')), '') = '';

COMMIT;

-- 校验：修复后下面的查询应返回 2 条（并且两条 task_id 相同）。
-- SELECT id, type, task_id, upstream_task_id FROM logs
--  WHERE task_id = 'task_5CZa6F1aU3XkGWyeyQT0jiHtDaL7kX6I'
--     OR upstream_task_id = 'task_RmrVYYfAJV4COAJFqWlP1aIo9GbeZZbM';
