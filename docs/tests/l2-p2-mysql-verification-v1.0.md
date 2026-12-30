# L2-P2 MySQL 真库非破坏验证报告（GAP-13，v1.0）

- 对应小项：`test/l2-p2-masking-and-audit-flag`（C 部分）
- 验证日期：2026-12-30
- 验证目标：在本机真实 MySQL 8.0.12 上验证联合主键原子占位防重放（并发仅 1 成功、其余 1062）与 utf8mb4 JSON / 特殊字符 / `DATETIME(3)` 写入读回一致性，并确认既有业务表零改动、临时表零残留。

---

## 1. 环境、凭据与防破坏边界

- 客户端：`/d/Service/phpstudy_pro/Extensions/MySQL8.0.12/bin/mysql.exe`（密码统一通过环境变量 `MYSQL_PWD` 传入，不在命令行 `-p` 明文暴露）。
- 服务端：phpStudy MySQL **8.0.12**，地址 `127.0.0.1:3306`，用户 `OpenESB`，本地测试库凭据 `OpenESB` / `OpenESB`，库名 **`openesb`**（全程未连接、未查询或修改任何其他数据库）。
- 账号权限（`SHOW GRANTS` 只读核对）：`GRANT ALL PRIVILEGES ON openesb.* TO 'OpenESB'@'localhost'`。
- **初始状态说明**：开始验证前本机 `phpStudySrv` 服务与 `mysqld` 进程均未运行，`3306` 端口连接被拒绝（`ERROR 2003 ... 10061`）。为完成真库验证，临时启动 `mysqld.exe` 加载既有 `my.ini`（未修改任何 MySQL 配置文件）；验证结束后关闭该临时进程并确认 `3306` 端口恢复关闭（回到验证前的停止状态）。
- **非破坏铁律执行确认**：
  - 仅 `CREATE` / `DROP` 了 `tmp_l2p2_claim`、`tmp_l2p2_claim_myisam`、`tmp_l2p2_log` 三张 `tmp_l2p2_` 前缀临时表（均建在 `openesb` 库内，用后 DROP）。
  - 对 `esb_call_log`、`esb_request_claim` **只执行了只读语句**（`SELECT COUNT(*)`、`SHOW CREATE TABLE`、查询 `information_schema`），未执行任何 `INSERT` / `UPDATE` / `DELETE` / `TRUNCATE` / `ALTER` / `DROP`。
  - 一次性验证 Go 程序源码、二进制和运行日志全部放在系统临时目录 `%TEMP%/l2p2-mysql-verify-871/`，运行结束后**已连同目录彻底删除**。

---

## 2. 既有表只读基线与重要环境发现

### 2.1 只读行数基线

验证前后行数对比（业务表零写入的直接证据）：

| 表名 | 验证前 `SELECT COUNT(*)` | 验证后 `SELECT COUNT(*)` |
|---|---|---|
| `esb_call_log` | 43 | **43**（不变） |
| `esb_request_claim` | 11 | **11**（不变） |

### 2.2 重要发现：本机既有业务表实际是 MyISAM + utf8（utf8mb3）

只读 `SHOW CREATE TABLE esb_request_claim` 实测结果：
```sql
CREATE TABLE `esb_request_claim` (
  `system_code` varchar(128) NOT NULL,
  `request_id` varchar(128) NOT NULL,
  `claim_status` varchar(16) NOT NULL,
  `created_at` bigint(20) NOT NULL,
  `updated_at` bigint(20) NOT NULL,
  PRIMARY KEY (`system_code`,`request_id`),
  KEY `idx_claim_status` (`claim_status`,`updated_at`)
) ENGINE=MyISAM DEFAULT CHARSET=utf8
```
`esb_call_log` 实测同样为 `ENGINE=MyISAM ... DEFAULT CHARSET=utf8`（列含 `req_headers_json json NOT NULL`、`created_at datetime(3)` 等）。

原因分析（`internal/auditstore` 代码只读核对，未修改）：
- 代码中 `requestClaimSchema` 建表语句末尾没有显式指定 `ENGINE=InnoDB` 与 `DEFAULT CHARSET=utf8mb4`，直接继承了服务器的默认值。
- phpStudy 自带 `my.ini` 配置了 `default-storage-engine=MyIsam`、`character-set-server=utf8`（MySQL 中 `utf8` 为 3 字节 `utf8mb3` 别名）。
- 影响评估：
  1. 单行 `INSERT` 依赖主键唯一索引防重放在 MyISAM 下依然原子生效（下文实测证明），但 MyISAM 使用**表级锁**而非行级锁，不支持事务回滚，高并发写入时锁竞争大于 InnoDB。
  2. 若服务器默认字符集后续改为 `utf8mb4` 而默认引擎仍为 MyISAM，按原样 DDL 建 `(VARCHAR(128), VARCHAR(128))` 联合主键会因 `128*4*2 = 1024` 字节超过 MyISAM 单索引 **1000 字节上限**直接报 **`Error 1071 (42000): Specified key was too long`**（本次用 `tmp_l2p2_claim_myisam` 配 `utf8mb4` 建表时真实复现了该报错）。

---

## 3. 验证一：并发原子占位防重放（联合主键 1062 去重）

### 3.1 临时表 DDL

为对照 2.2 的发现，分别建了 InnoDB/utf8mb4 与现网同引擎同字符集（MyISAM/utf8）两张临时表（均只含 `tmp_l2p2_` 前缀）：

```sql
CREATE TABLE tmp_l2p2_claim (
  system_code VARCHAR(128) NOT NULL,
  request_id VARCHAR(128) NOT NULL,
  claim_status VARCHAR(16) NOT NULL,
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL,
  PRIMARY KEY (system_code, request_id),
  INDEX idx_claim_status (claim_status, updated_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- tmp_l2p2_claim_myisam 同上，ENGINE=MyISAM DEFAULT CHARSET=utf8（与现有 esb_request_claim 一致）
```

### 3.2 并发模型

- Go `database/sql` 连接池 `SetMaxOpenConns(128)`，DSN 指定 `charset=utf8mb4&parseTime=true`。
- 每轮 **50 个并发 goroutine**，通过共享 `start` channel 屏障同时放行，对同一 `(system_code, request_id) = ('L2P2_SYS_A', <本轮 request_id>)` 执行单条 `INSERT INTO <tmp表> ... VALUES (...)`。
- 统计 `err == nil` 且 `RowsAffected()==1` 的成功数、`errors.As` 判定 `*mysql.MySQLError.Number == 1062` 的重复键错误数、其他错误数，并立即 `SELECT COUNT(*)` 核对实际落库行数。
- 每种引擎各跑 **5 轮**（共 10 轮 × 50 = 500 次并发插入尝试）。

### 3.3 真实运行输出（退出码 0）

```
connected: version=8.0.12 database=openesb character_set_connection=utf8mb4
existing business rows BEFORE: esb_call_log=43 esb_request_claim=11
created tmp_l2p2_claim
  engine=InnoDB round=1 workers=50 key=(L2P2_SYS_A,req-concurrent-InnoDB-r01): ok=1 err1062=49 otherErr=0 rowCount=1 samples=[]
  engine=InnoDB round=2 workers=50 key=(L2P2_SYS_A,req-concurrent-InnoDB-r02): ok=1 err1062=49 otherErr=0 rowCount=1 samples=[]
  engine=InnoDB round=3 workers=50 key=(L2P2_SYS_A,req-concurrent-InnoDB-r03): ok=1 err1062=49 otherErr=0 rowCount=1 samples=[]
  engine=InnoDB round=4 workers=50 key=(L2P2_SYS_A,req-concurrent-InnoDB-r04): ok=1 err1062=49 otherErr=0 rowCount=1 samples=[]
  engine=InnoDB round=5 workers=50 key=(L2P2_SYS_A,req-concurrent-InnoDB-r05): ok=1 err1062=49 otherErr=0 rowCount=1 samples=[]
  engine=InnoDB composite-PK check different system_code inserted rows=1
created tmp_l2p2_claim_myisam
  engine=MyISAM round=1 workers=50 key=(L2P2_SYS_A,req-concurrent-MyISAM-r01): ok=1 err1062=49 otherErr=0 rowCount=1 samples=[]
  engine=MyISAM round=2 workers=50 key=(L2P2_SYS_A,req-concurrent-MyISAM-r02): ok=1 err1062=49 otherErr=0 rowCount=1 samples=[]
  engine=MyISAM round=3 workers=50 key=(L2P2_SYS_A,req-concurrent-MyISAM-r03): ok=1 err1062=49 otherErr=0 rowCount=1 samples=[]
  engine=MyISAM round=4 workers=50 key=(L2P2_SYS_A,req-concurrent-MyISAM-r04): ok=1 err1062=49 otherErr=0 rowCount=1 samples=[]
  engine=MyISAM round=5 workers=50 key=(L2P2_SYS_A,req-concurrent-MyISAM-r05): ok=1 err1062=49 otherErr=0 rowCount=1 samples=[]
  engine=MyISAM composite-PK check different system_code inserted rows=1
```
（注：该日志已随临时目录删除，以上为运行结束即读取的原始完整标准输出；内容未删改。）

结论：在 InnoDB/utf8mb4 与现网一致的 MyISAM/utf8 两种引擎下，**10/10 轮均严格只有 1 个请求插入成功、其余 49 个全部收到 MySQL 错误码 1062（`Duplicate entry`）、0 个非预期错误，表中该键行数恒为 1**；相同 `request_id` 配不同 `system_code`（`L2P2_SYS_B`）可正常插入（`rows=1`），证明联合主键 `(system_code, request_id)` 边界正确。因此代码依赖的数据库原子占位约束真实有效。

---

## 4. 验证二：`tmp_l2p2_log` utf8mb4 JSON 与特殊字符写入读回

### 4.1 临时表与测试数据

```sql
CREATE TABLE tmp_l2p2_log (
  id BIGINT NOT NULL AUTO_INCREMENT,
  request_id VARCHAR(128) NOT NULL,
  req_headers_json JSON NOT NULL,
  resp_body LONGTEXT NULL,
  created_at DATETIME(3) NOT NULL,
  PRIMARY KEY (id),
  KEY idx_request_id (request_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci
```
测试 JSON 包含：中文字段名与中文值（`金额`、`备注`、`中文单号`）、`<script>alert('xss"\')</script>`、双引号、反斜杠、换行 `\n`、制表符 `\t`、`&`、emoji `🚀🔥`；使用 `json.Encoder` + `SetEscapeHTML(false)` 保留字面量 `<script>`（注：Go 标准库 `json.Marshal` 默认会把 `<>&` 转义为 `\u003c` 等，属 JSON 合法转义，解码后语义完全等价；首轮脚本用 `Marshal` 时 `bodyJSONEqual` 已为 `true`，关闭 HTML 转义后又额外验证了字面量 `<script>` 原样落库）。`created_at` 传入精确到毫秒 `.789` 的时间戳。

### 4.2 实测读回输出

```
created tmp_l2p2_log (SHOW CREATE contains utf8mb4=true, json=true, datetime(3)=true)
tmp_l2p2_log readback: id=1 request_id=req-json-utf8mb4-001 bodyJSONEqual=true headersJSONEqual=true createdAtDiffMs=0 bodyHasScript=true emojiIntact=true
```
说明：
- `bodyJSONEqual=true` / `headersJSONEqual=true`：读回 JSON 文本经 `encoding/json` 反序列化后与写入原对象 `reflect.DeepEqual` 完全一致（MySQL JSON 类型会规范化键顺序与空白，故按语义比较而非逐字节比较，键顺序变化不影响内容完整性）。
- `createdAtDiffMs=0`：`DATETIME(3)` 毫秒精度无损往返。
- `bodyHasScript=true`、`emojiIntact=true`：字面量 `<script>` 与 4 字节 emoji 在 `utf8mb4` 下原样保存，无截断、无乱码、无二次转义破坏。

---

## 5. 清理确认（Go 自检 + 独立客户端复检）

验证程序最后执行：
```sql
DROP TABLE IF EXISTS tmp_l2p2_claim, tmp_l2p2_claim_myisam, tmp_l2p2_log;
```
并查询 `information_schema.TABLES` 检查 `tmp_l2p2_` 前缀残留，程序自检输出：
```
cleanup verified: leftover tmp_l2p2_ tables (LEFT)=0 (LIKE)=0; existing business rows AFTER: esb_call_log=43 esb_request_claim=11
ALL MYSQL VERIFICATION CHECKS PASSED
```

随后用独立 `mysql.exe` 客户端（`MYSQL_PWD` 传密，只读查询）再次复核：
```sql
SELECT COUNT(*) AS tmp_l2p2_count FROM information_schema.TABLES
 WHERE TABLE_SCHEMA='openesb' AND LEFT(TABLE_NAME, 9)='tmp_l2p2_';
SELECT COUNT(*) AS esb_call_log_rows FROM esb_call_log;
SELECT COUNT(*) AS esb_request_claim_rows FROM esb_request_claim;
```
输出：
```
tmp_l2p2_count
0
esb_call_log_rows
43
esb_request_claim_rows
11
```
最后停止临时启动的 `mysqld`，`netstat` 确认 `3306` 无监听（回到验证前未运行状态）。临时 Go 源码、`go.mod`/`go.sum` 副本、`verify.exe`、日志文件所在目录 `%TEMP%/l2p2-mysql-verify-871` 已 `rm -rf` 删除；仓库 `go.mod`/`go.sum` 全程未改。

---

## 6. GAP-13 对照说明与遗留建议

### 已有真库证据（本次只读复核确认）
- 本机 `openesb` 库中 `esb_call_log` 与 `esb_request_claim` 已存在并有真实历史数据（分别 43、11 行），说明此前审计/占位流程在本机真库跑通过；表结构具备联合主键 `(system_code, request_id)`、JSON 列与 `DATETIME(3)` 列。

### 本次新补的真库证据
1. 并发 50 线程同键 `INSERT` 在真实 MySQL 8.0.12 上严格 1 成功 + 49 次 `1062`，且 InnoDB（utf8mb4）与现网当前 MyISAM（utf8）均验证通过；跨 `system_code` 同 `request_id` 不冲突。
2. 真库 `utf8mb4` JSON 列写入中文、`<script>`、引号、反斜杠、换行、emoji 后读回语义与字符完全一致，`DATETIME(3)` 毫秒精度无损。
3. 验证了非破坏测试与清理闭环（临时表 0 残留、业务表行数前后不变）。

### 仍需目标环境验证 / 建议后续处理（本轮不在权限范围，未执行）
1. **引擎与字符集未在 DDL 中显式声明（建议归口 P1/集成层评估）**：当前代码 `requestClaimSchema` 与 `esb_call_log` 建表 SQL 未写死 `ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`，导致在 phpStudy 默认配置下落成 MyISAM + utf8mb3。建议后续在 `internal/auditstore` 归属线评估显式声明 `ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`；存量 MyISAM 表的 `ALTER TABLE ... ENGINE=InnoDB` 属于破坏性/需维护窗口操作，须由用户拍板后在运维窗口执行，本次绝不触碰。
2. **全链路审计写入 + claim 状态流转真库测试**：本次用独立 SQL 直测数据库约束本身，未直接驱动 `auditstore.AsyncStore` 跑批量异步落库、`UpdateClaimStatus`、15 分钟 reaper 与审计写入同事务/顺序一致性（这些涉及 P1 线正在改动的 `internal/auditstore`），建议 P1 合入后在目标 Linux/MySQL 环境用专用测试库跑全链路集成测试。
3. **MyISAM 高并发表锁与故障恢复**：目标生产若同为 MyISAM，需关注表锁竞争与崩溃后表修复风险；建议在目标生产 MySQL 配置（确认 InnoDB 默认）下复测并发吞吐。
