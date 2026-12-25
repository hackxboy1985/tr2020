-- 步骤 3/4：更新日志 task_id（及 other.task_id）
-- 预期：logs_rows_updated=20968, logs_still_upstream=0
USE `new-api`;

START TRANSACTION;

UPDATE logs l
JOIN taskid_local_map_20261225 m ON m.upstream_id = l.upstream_task_id
SET l.other = CASE
        WHEN l.other IS NOT NULL AND JSON_VALID(l.other)
             AND JSON_UNQUOTE(JSON_EXTRACT(l.other, '$.task_id')) = m.upstream_id
        THEN JSON_SET(l.other, '$.task_id', m.local_id)
        ELSE l.other
    END,
    l.task_id = m.local_id
WHERE l.task_id = m.upstream_id;

SELECT ROW_COUNT() AS logs_rows_updated;

SELECT COUNT(*) AS logs_still_upstream
FROM logs l JOIN taskid_local_map_20261225 m ON m.upstream_id = l.upstream_task_id
WHERE l.task_id = m.upstream_id;

COMMIT;
