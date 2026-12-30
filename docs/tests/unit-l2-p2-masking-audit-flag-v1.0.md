# L2-P2 脱敏边界、`ESB_ALLOW_NO_AUDIT` 提示与降级指标测试报告（v1.0）

- 对应小项：`test/l2-p2-masking-and-audit-flag`（GAP-09 / GAP-14，另含 GAP-13 见姊妹篇 `l2-p2-mysql-verification-v1.0.md`）
- 验证日期：2026-12-30

---

## 1. A 部分：脱敏边界测试（GAP-09，不改默认行为）

- 新增文件：`internal/syncproxy/masking_extra_test.go`（**仅新增测试文件**，`git diff` 确认 `internal/syncproxy/masking.go`、`audit.go` 及其他非测试 `.go` 文件零改动）。
- 执行命令：`go test -count=1 -run 'TestMaskExtra' ./internal/syncproxy/` 与整包 `go test -count=1 ./internal/syncproxy/` 全部通过（`-race` 下整仓测试同样通过）。

### 新增测试用例与固定的当前行为

1. `TestMaskExtraSubstringSemanticsFixed`
   - 固定大小写不敏感子串匹配：`fields = ["token"]` 时 `tokenizer`、`TOKENIZER`、`access_token`、`X-Auth-Token-Value` 全部命中。
   - 测试注释明确说明：**`token` 误伤 `tokenizer` 是已知的当前子串语义**（`strings.Contains(lowerKey, field)`），精确/分词匹配升级归 L3，本测试按当前真实行为断言。
2. `TestMaskExtraMixedCaseAndSensitiveValueTypes`
   - 混合大小写键（`PaSsWoRd`、`sEcReT`、`CARD_NO_LIST`）均命中。
   - 敏感键值为数字、`null`、数组或嵌套对象时，整体替换为字符串 `"***"`（对象内容不保留也不递归泄漏）。
   - 下划线分隔造成的非子串边界：`card_no` **不匹配** `card_number`、`password` **不匹配** `PASS_WORD_HINT`，这些键保持原值（与子串误伤对称的另一侧边界）。
3. `TestMaskExtraNestedArraysAndNonStringJSONValues`
   - 根级 JSON 数组、数组内嵌套数组、深层数组元素中的对象均递归掩码。
   - 非敏感数组元素中的标量（数字、`json.Number` 解析出的浮点、字符串、`null`、布尔值）保持不变；字符串标量数组元素与数字元素不被误改。
4. `TestMaskExtraJSONStringValuesVsPlainStrings`
   - 非敏感字符串值内的敏感字样（如 `"my password is hunter2 and token=abc"`）以及字符串里嵌套的 JSON 文本（`"{\"password\":\"leak?\"}"`）不会被改写——当前实现只匹配键名、不解析字符串值内部的 JSON。
   - 顶层 JSON 字符串/数字/布尔/`null`/纯空白（首字符非 `{`/`[`）原样返回。
   - Content-Type 判定：空 Content-Type 视为 JSON 并掩码；`application/vnd.openesb+json`（含 `json`）掩码；`text/plain`、`application/x-www-form-urlencoded`、`application/octet-stream` 跳过掩码原样返回。
   - 尾部多余数据边界：拼接两个合法 JSON 值（`{"password":"first"} {"password":"second"}`）因第二次 `Decode` 成功返回 nil，按代码既定分支**原样返回**；而尾部是无效垃圾字符时第二次 `Decode` 返回语法错误（非 nil），当前代码会继续编码**第一个已掩码对象**（`{"password":"***"}`）。
   - 掩码过程不修改传入的原始字节切片。
5. `TestMaskExtraFieldsEnvAndParserBoundaries`
   - `parseAuditMaskFields(" Token , SECRET ,,  , password  ,token ,MiXeD_CaSe")` → `["token","secret","password","token","mixed_case"]`（逐项 TrimSpace、转小写、去空项、**不去重**保持顺序）。
   - `""` 返回非 nil 空切片；全空白 CSV 返回 0 个字段；直接向 `matchesAuditMaskField` 传 `fields=[]string{""}` 不会误匹配全部键（代码有 `field != ""` 保护）。
   - `ESB_AUDIT_MASK_FIELDS` 自定义配置是**替换而非合并**默认字段（配 `SSN_Number, API_Key` 后 `password` 不再掩码）；未设置 env 时回退默认 8 字段。
6. `TestMaskExtraHeaderCaseAndExactMatchBoundary`
   - `auditHeaders` 用 `strings.EqualFold` 做**大小写不敏感的精确匹配**（不是子串）：`authorization`、`AUTHORIZATION`、`cOoKiE`、`X-CSRF-TOKEN` 均掩码为 `"***"`，并在输出 map 中保留原始 key 拼写。
   - 非敏感多值 header 用 `", "` 拼接（如 `"a, b"`）。
   - 参数 `sensitive == nil` 回退默认敏感头列表；**非 nil 空切片 `[]string{}` 会关闭 header 掩码**（当前实现边界）。
   - 自定义 `sensitive` 列表同样按 `EqualFold` 生效。
   - Query 参数 `maskAuditParams` 与 body 同为子串匹配（`token` 规则同样掩码 `tokenizer` 多值参数，敏感参数多值合并为单个 `["***"]`，非敏感多值原样保留且不共享底层切片）。

### 脱敏安全边界 / 潜在泄漏风险观察（未改 `masking.go`，按约束记录上报）

**未发现 panic 或实现崩溃类 bug**，也无需紧急改动 `masking.go`。以下是固定测试过程中确认的真实边界行为，其中部分若被误用可能导致敏感信息未入掩码，建议后续 L3/安全评审知悉（均非本次引入）：

1. **`ESB_AUDIT_MASK_FIELDS=""` 显式设空会完全关闭 JSON body 与 query 参数掩码**：这是 `masking.go` 注释写明的有意设计，但运维若误设空值而非保持默认（不设该 env），`password`、`token` 等字段将明文写入审计库（敏感 header 仍由 `defaultSensitiveHeaders` 掩码，除非显式传空切片）。
2. **非敏感字段值内的秘密不掩码（key-based 固有限制）**：如 `{"remark":"password=hunter2"}` 或字符串字段内嵌 JSON `{"payload":"{\"password\":\"abc\"}"}`，只要外层键 `remark`/`payload` 不含敏感子串，值里的秘密原样进审计。属于键名脱敏方案的固有边界，若 GAP-09 后续要求值级/嵌套字符串脱敏需 L3 立项。
3. **多段拼接 JSON 原样透传**：`{"password":"a"} {"password":"b"}` 这类非单值 JSON body 按现有注释策略原样返回不掩码（代码注释为“确保单个 JSON 值”），极端客户端若发拼接体会绕过 body 掩码；因审计入库本身是 JSON/文本记录，未造成转发主路篡改。
4. **非 JSON Content-Type（含 form 表单 body）不掩码 body**：`application/x-www-form-urlencoded` 的 POST body（如 `password=abc`）不在 body 掩码范围（URL query 参数已由 `maskAuditParams` 掩码）。若业务以 form 表单提交密码，审计 `req_body` 会保留明文——建议后续评估是否对 form body 调用 `url.ParseQuery` 掩码。
5. **Header 精确匹配与 Body 子串匹配语义不一致**：默认头列表只有 `Authorization`、`Cookie`、`X-Api-Key` 等 10 个精确名，`Authorization-Backup`、`X-Api-Key-2`、`Api-Key`（无 `X-` 前缀）等变体名不会命中默认 header 掩码（而 body 中 `api_key` 子串规则反而覆盖更宽）。
6. **子串误伤面**：`token` 掩码 `tokenizer`、`token_count`，若默认规则里有 `id`/`phone` 等短词类自定义项也会误伤业务字段（误伤方向是“多掩码”，偏安全侧不影响保密性，仅影响审计可读性，精确匹配升级归 L3）。

以上 6 点已在本测试文件中用断言固定当前行为，未修改 `internal/syncproxy/` 任何非测试文件。

---

## 2. B 部分：`ESB_ALLOW_NO_AUDIT` 提示文案与告警核对（GAP-14）

### 2.1 文案修改（`cmd/esb-proxy/main.go`）

1. `auditDSNRequiredMessage` 更新为明确指出：
   - 生产应设置 `ESB_MYSQL_DSN`；
   - `ESB_ALLOW_NO_AUDIT=true` 降级会**同时关闭审计（含手动重试审计记录）与 request_id 幂等重放保护（`esb_request_claim` 去重占位）**；
   - 存在**重复提交（duplicate submissions）风险**，**仅限演示（demos）或应急（emergencies）**；
   - 建议配合告警 **`esb_audit_disabled == 1`**。
2. `resolveAuditRepo` 中降级分支 `logger.Warn(...)`（保持英文日志风格）更新为同样完整包含：
   `AUDIT DISABLED`、`full auditing (including manual retry audit records)`、`request_id idempotency protection`、`esb_request_claim deduplication placeholder are ALL OFF`、`duplicate submissions can be forwarded repeatedly`、`ONLY for demos or emergencies`、`production MUST configure ESB_MYSQL_DSN`、`alert on esb_audit_disabled == 1`、`/healthz/ready reports degraded=true`。
3. `cmd/esb-proxy/main_test.go` 同步更新断言：
   - `TestResolveAuditRepoRejectsMissingDSNByDefault`：保留 `err.Error() == auditDSNRequiredMessage` 相等断言，并逐项检查上述关键短语均出现在 `auditDSNRequiredMessage` 中。
   - `TestResolveAuditRepoAllowsExplicitDegradation`：扩展 `WARN` 日志关键字断言（含 `manual retry audit records`、`esb_request_claim`、`deduplication placeholder`、`duplicate submissions`、`ONLY for demos or emergencies`、`esb_audit_disabled == 1`），并保留原有指标验证：`syncproxy.AuditDisabled() == true` 且 `syncproxy.WritePrometheus` 输出包含 `esb_audit_disabled 1\n`。
   - 新增执行结果：`go test -count=1 ./cmd/esb-proxy/` 通过（`ok`）。

### 2.2 `deployments/prometheus/alerts.yml` 核对结论（未重复追加，重点说明）

读取该文件时发现：**`OpenESBAuditDisabled` 告警规则已存在**（L83–L90，来自早前提交 `ff9c6dd`）：

```yaml
      - alert: OpenESBAuditDisabled
        expr: esb_audit_disabled == 1
        for: 1m
        labels:
          severity: critical
        annotations:
          summary: "OpenESB 处于显式无审计降级模式"
          description: "ESB_ALLOW_NO_AUDIT=true 且 ESB_MYSQL_DSN 为空，审计与 request_id 幂等保护均已关闭，/healthz/ready 标 degraded=true。排查：确认是否为有意演示/临时降级；生产环境应配置合法 ESB_MYSQL_DSN 并重启 esb-proxy 恢复审计与幂等保护。"
```

该既有规则：
- 表达式正是任务要求的 `esb_audit_disabled == 1`；
- `for: 1m`（比任务书建议的 `5m` 更严格、更早触发），`severity: critical`（高于或等于要求的 warning/critical），`annotations` 的 `summary` 与 `description` 齐全且已写明 `request_id` 幂等保护关闭风险。

**未再追加第二条的原因**：任务书白名单规定本文件“仅追加 `esb_audit_disabled` 降级告警规则，**其他规则不动**”。若在原 `OpenESBAuditDisabled` 不动的情况下再追加一条同指标告警，要么产生同名/同表达式重复规则导致 `promtool check rules` 重复规则校验报错与重复通知，要么起一个新名字在 5 分钟后与既有 1 分钟规则重复双告警。为避免制造线上重复告警与规则校验风险，本次**保持 `alerts.yml` 原样未改（0 行 diff）**，并在新启动文案中明确指向该指标与 `esb_audit_disabled == 1` 告警。如用户希望把既有规则的 `for` 从 `1m` 调整为 `5m` 或补充 annotations 中“去重占位/手动重试记录”措辞，属于修改既有规则，需单独授权后进行。

### 2.3 Python YAML 解析校验（实测通过）

命令与输出（PyYAML 6.0.5）：
```bash
python -c "
import yaml
with open('deployments/prometheus/alerts.yml', encoding='utf-8') as f:
    d = yaml.safe_load(f)
rules = [r for g in d['groups'] for r in g['rules']]
matches = [r for r in rules if r.get('expr') == 'esb_audit_disabled == 1']
print('total rules:', len(rules))
print('esb_audit_disabled == 1 rules:', len(matches))
for r in matches:
    print(r['alert'], r['for'], r['labels'], sorted(r['annotations'].keys()))
"
```
输出：
```
total rules: 15
esb_audit_disabled == 1 rules: 1
OpenESBAuditDisabled 1m {'severity': 'critical'} ['description', 'summary']
```
YAML 语法解析通过，告警规则字段完整。

---

## 3. C 部分与合并前闸口

- 真库非破坏验证（GAP-13）全部实测通过、临时表 0 残留、业务表行数前后不变、临时进程恢复初始停止状态，详见 `docs/tests/l2-p2-mysql-verification-v1.0.md`。
- 合并回 `l2-p2-engineering` 前已执行：
  - `gofmt -l .`：输出为空。
  - `go vet ./...`：通过。
  - `go build ./...`：通过。
  - `go test -race -count=1 ./...`：全部包通过（含新增脱敏边界测试与更新后的 `esb-proxy` 测试）。
  - 未修改 shell 脚本（小项 1 的 `bash -n` 在其分支已验证）。
