-- ============================================================================
-- 续跑：上一轮已成功建了 logs_taskid_bak_20261225（20968 行），
-- 但 tasks_taskid_bak_20261225 是空表（SELECT DISTINCT 大 JSON 太慢被中止），后续未执行。
-- 本脚本重新建临时映射表，补 tasks 备份（用 EXISTS，不用 DISTINCT），再执行更新。
-- 先确认 logs_taskid_bak_20261225 仍有 20968 行；确认后在同一 MySQL 会话执行全文。
-- ============================================================================

USE `new-api`;
DROP TEMPORARY TABLE IF EXISTS tmp_local_task_id_map;

CREATE TEMPORARY TABLE tmp_local_task_id_map AS
SELECT
    upstream_task_id AS upstream_id,
    MIN(CASE WHEN task_id LIKE 'task\_%' AND task_id <> upstream_task_id THEN task_id END) AS local_id
FROM logs
WHERE upstream_task_id <> ''
GROUP BY upstream_task_id
HAVING COUNT(DISTINCT task_id) > 1
   AND COUNT(DISTINCT CASE WHEN task_id LIKE 'task\_%' AND task_id <> upstream_task_id THEN task_id END) = 1;
ALTER TABLE tmp_local_task_id_map ADD PRIMARY KEY (upstream_id);

SELECT COUNT(*) AS groups FROM tmp_local_task_id_map;
SELECT COUNT(*) AS logs_to_update
FROM logs l JOIN tmp_local_task_id_map m
  ON l.upstream_task_id = m.upstream_id AND l.task_id = m.upstream_id;
SELECT COUNT(*) AS logs_backup FROM logs_taskid_bak_20261225;

-- 补 tasks 备份（之前那张是空的）
TRUNCATE TABLE tasks_taskid_bak_20261225;
INSERT INTO tasks_taskid_bak_20261225
SELECT t.* FROM tasks t
WHERE COALESCE(JSON_UNQUOTE(JSON_EXTRACT(t.private_data, '$.public_task_id')), '') = ''
  AND EXISTS (
      SELECT 1 FROM tmp_local_task_id_map m
      WHERE m.upstream_id = t.task_id
         OR m.upstream_id = JSON_UNQUOTE(JSON_EXTRACT(t.private_data, '$.upstream_task_id'))
  );

CREATE TABLE taskid_local_map_bak_20261225 AS
SELECT * FROM tmp_local_task_id_map;

SELECT
    (SELECT COUNT(*) FROM logs_taskid_bak_20261225) AS logs_backup,
    (SELECT COUNT(*) FROM tasks_taskid_bak_20261225) AS tasks_backup,
    (SELECT COUNT(*) FROM taskid_local_map_bak_20261225) AS map_backup;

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

-- 校验：missing_pub 应剩 22（原本本地ID就正确的任务），冲突分组应为 0。
SELECT COUNT(*) AS missing_pub
FROM tasks
WHERE submit_time >= 1798181974
  AND (JSON_UNQUOTE(JSON_EXTRACT(private_data, '$.public_task_id')) IS NULL
       OR JSON_UNQUOTE(JSON_EXTRACT(private_data, '$.public_task_id')) = '');
