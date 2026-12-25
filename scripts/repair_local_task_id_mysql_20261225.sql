-- ============================================================================
-- 一次性历史数据修复（MySQL，生产库 new-api）：
-- 修复「统一任务号」相关改动留下的混合任务号日志，把误写成上游任务ID的 task_id 改回本地公开任务ID（task_xxxx）。
-- 修复后同一 upstream_task_id 下所有日志的 task_id 均为本地公开任务ID。
-- 本 SQL 会先把将被修改的行备份到备份表，再执行更新。
-- 用法：先看预览；确认后在有 UPDATE/CREATE 权限的会话中按顺序执行全文。
-- 建议：执行前再 mysqldump 备份 logs/tasks；备份表已存在时会报错中止（不覆盖旧备份）。
-- ============================================================================

USE `new-api`;
DROP TEMPORARY TABLE IF EXISTS tmp_local_task_id_map;

-- 1) 找出混合任务号分组并确定唯一的本地公开ID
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

 -- 预览：2026-12-25 16:35 为 groups=20968、logs_to_update=20968（以实际结果为准）
 -- MySQL 不允许同一条语句多次引用同一张临时表（1137 Can't reopen table），拆成两条。
 SELECT COUNT(*) AS groups FROM tmp_local_task_id_map;
 SELECT COUNT(*) AS logs_to_update
 FROM logs l JOIN tmp_local_task_id_map m
   ON l.upstream_task_id = m.upstream_id AND l.task_id = m.upstream_id;

-- 2) 备份即将被修改的旧日志/任务行（在 START TRANSACTION 前执行，CREATE TABLE 会隐式提交）
CREATE TABLE logs_taskid_bak_20261225 LIKE logs;
INSERT INTO logs_taskid_bak_20261225
SELECT l.* FROM logs l
JOIN tmp_local_task_id_map m ON m.upstream_id = l.upstream_task_id
WHERE l.task_id = m.upstream_id;

CREATE TABLE tasks_taskid_bak_20261225 LIKE tasks;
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

-- 备份行数校验（logs_backup 应等于上面的 logs_to_update；tasks_backup/map_backup 也应有值）
SELECT
    (SELECT COUNT(*) FROM logs_taskid_bak_20261225) AS logs_backup,
    (SELECT COUNT(*) FROM tasks_taskid_bak_20261225) AS tasks_backup,
    (SELECT COUNT(*) FROM taskid_local_map_bak_20261225) AS map_backup;

-- 3) 执行修改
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

-- 校验：本次样例（id 222794 退款、222785 消费）修复后应为：
--   222794: task_id=task_5CZa...  upstream_task_id=task_Rmr...  other.task_id=task_5CZa...
--   222785: task_id=task_5CZa...  upstream_task_id=task_Rmr...
-- SELECT id, type, task_id, upstream_task_id, JSON_UNQUOTE(JSON_EXTRACT(other, '$.task_id'))
-- FROM logs WHERE id IN (222785, 222794);
--
-- 回滚（需要时；应在数据未被其它操作改动前执行）：
-- UPDATE logs l JOIN logs_taskid_bak_20261225 b ON b.id = l.id
--   SET l.task_id = b.task_id, l.other = b.other;
-- UPDATE tasks t JOIN tasks_taskid_bak_20261225 b ON b.id = t.id
--   SET t.private_data = b.private_data;
