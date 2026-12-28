-- OpenESB L2-P0 MySQL 初始化脚本（v1.0）
-- 与 docs/overview/project-overview-v1.0.md 5.9 一致。
-- 安全提示：下方 'openesb'@'%' 的 IDENTIFIED BY 值为占位符，独立执行前必须替换成强密码；
-- 在 docker-compose.yml 中，官方 mysql:8.0 镜像会先按 MYSQL_USER/MYSQL_PASSWORD 创建账号，
-- 因此 CREATE USER IF NOT EXISTS 不会用占位符创建/覆盖账号，口令仅来自 .env 注入。
--
-- 表结构由程序首次刷盘时自动创建：esb_call_log、esb_request_claim（以及配置库中的表）。
-- 若账号无 CREATE/ALTER 权限，请先按白皮书 4.10.2 手工建表（system_code VARCHAR(128) 直接建对）。
-- DSN 必须包含 parseTime=true，示例：
--   openesb:<强密码>@tcp(127.0.0.1:3306)/openesb?parseTime=true&charset=utf8mb4&loc=Local
-- 保留 esb_call_log 与 esb_request_claim 历史数据，不要随意清空 esb_request_claim。

CREATE DATABASE IF NOT EXISTS openesb DEFAULT CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
CREATE USER IF NOT EXISTS 'openesb'@'%' IDENTIFIED BY '<REPLACE_WITH_STRONG_MYSQL_PASSWORD>';
GRANT SELECT, INSERT, UPDATE, DELETE, CREATE, ALTER, INDEX ON openesb.* TO 'openesb'@'%';
FLUSH PRIVILEGES;
