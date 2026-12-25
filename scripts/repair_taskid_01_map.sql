-- 步骤 1/4：建立持久映射表（普通表，不再是 TEMPORARY，所以每一步可以单独连接执行）
-- 预期：groups=20968, logs_to_update=20968, tasks_to_backup=20968
USE `new-api`;

CREATE TABLE taskid_local_map_20261225 AS
SELECT
    upstream_task_id AS upstream_id,
    MIN(CASE WHEN task_id LIKE 'task\_%' AND task_id <> upstream_task_id THEN task_id END) AS local_id
FROM logs
WHERE upstream_task_id <> ''
GROUP BY upstream_task_id
HAVING COUNT(DISTINCT task_id) > 1
   AND COUNT(DISTINCT CASE WHEN task_id LIKE 'task\_%' AND task_id <> upstream_task_id THEN task_id END) = 1;

ALTER TABLE taskid_local_map_20261225 ADD PRIMARY KEY (upstream_id);

SELECT COUNT(*) AS groups FROM taskid_local_map_20261225;
SELECT COUNT(*) AS logs_to_update
FROM logs l JOIN taskid_local_map_20261225 m
  ON l.upstream_task_id = m.upstream_id AND l.task_id = m.upstream_id;
SELECT COUNT(*) AS tasks_to_backup
FROM tasks t JOIN taskid_local_map_20261225 m ON t.task_id = m.upstream_id
WHERE COALESCE(JSON_UNQUOTE(JSON_EXTRACT(t.private_data, '$.public_task_id')), '') = '';
