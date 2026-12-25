-- 步骤 2/4：补齐备份表并核对数量
-- 上一轮已经成功建了 logs_taskid_bak_20261225（20968行），这里只核对，不再重建。
-- tasks_taskid_bak_20261225 之前是空表（0行），本步清空后从 task_id 索引关联重新写入。
-- 预期：logs_backup=20968, tasks_backup=20968, map_backup=20968
USE `new-api`;

SELECT COUNT(*) AS logs_backup FROM logs_taskid_bak_20261225;

TRUNCATE TABLE tasks_taskid_bak_20261225;
INSERT INTO tasks_taskid_bak_20261225
SELECT t.* FROM tasks t
JOIN taskid_local_map_20261225 m ON t.task_id = m.upstream_id
WHERE COALESCE(JSON_UNQUOTE(JSON_EXTRACT(t.private_data, '$.public_task_id')), '') = '';

CREATE TABLE taskid_local_map_bak_20261225 AS
SELECT * FROM taskid_local_map_20261225;
ALTER TABLE taskid_local_map_bak_20261225 ADD PRIMARY KEY (upstream_id);

SELECT
    (SELECT COUNT(*) FROM logs_taskid_bak_20261225) AS logs_backup,
    (SELECT COUNT(*) FROM tasks_taskid_bak_20261225) AS tasks_backup,
    (SELECT COUNT(*) FROM taskid_local_map_bak_20261225) AS map_backup;
