-- 步骤 4/4：回填任务 public_task_id，并做最终校验
-- 预期：tasks_rows_updated=20968, tasks_in_map_still_missing=0, missing_pub_since_start=22, logs_still_upstream=0
USE `new-api`;

START TRANSACTION;

UPDATE tasks t
JOIN taskid_local_map_20261225 m ON t.task_id = m.upstream_id
SET t.private_data = JSON_SET(
        CASE WHEN t.private_data IS NULL OR t.private_data = '' THEN '{}' ELSE t.private_data END,
        '$.public_task_id', m.local_id)
WHERE COALESCE(JSON_UNQUOTE(JSON_EXTRACT(t.private_data, '$.public_task_id')), '') = '';

SELECT ROW_COUNT() AS tasks_rows_updated;

SELECT COUNT(*) AS tasks_in_map_still_missing
FROM tasks t JOIN taskid_local_map_20261225 m ON t.task_id = m.upstream_id
WHERE COALESCE(JSON_UNQUOTE(JSON_EXTRACT(t.private_data, '$.public_task_id')), '') = '';

COMMIT;

SELECT COUNT(*) AS missing_pub_since_start
FROM tasks
WHERE submit_time >= 1798181974
  AND (JSON_UNQUOTE(JSON_EXTRACT(private_data, '$.public_task_id')) IS NULL
       OR JSON_UNQUOTE(JSON_EXTRACT(private_data, '$.public_task_id')) = '');

SELECT COUNT(*) AS logs_still_upstream
FROM logs l JOIN taskid_local_map_20261225 m ON m.upstream_id = l.upstream_task_id
WHERE l.task_id = m.upstream_id;
