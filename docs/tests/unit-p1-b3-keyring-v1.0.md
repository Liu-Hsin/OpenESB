# OpenESB L1 P1 B3 凭据密钥环与轮换单元测试报告 v1.0

| 项 | 内容 |
|---|---|
| 文档版本 | v1.0（首版） |
| 对应分支 | `feat/p1-b3-keyring` |
| 设计依据 | `docs/development/l1-p1-hardening-v1.0.md` 第 4.3 节、第 5 节、第 7 节 |
| 测试类型 | Go 单元测试（AES-GCM 真加密解密） |
| 结论 | **全部通过** |

## 1. 改动范围

- 新增 `pkg/secretbox/keyring.go`：`Keyring`、`NewKeyring(spec, legacyKey)`、`KeyringFromEnv()`、`SealWithKeyID` / `OpenWithKeyID`；`ESB_CREDENTIAL_KEYS` 解析 `kid:base64key,...`，首个为主密钥加密、其余仅解密；v2 密文格式 `v2:<kid>:<base64(nonce||ciphertext)>`；无 `v2:` 前缀的存量密文用 `ESB_CREDENTIAL_KEY` 按 v1 打开；未知 kid 或非法 v2 格式显式报错，不静默回退；仅配旧密钥时 `Seal` 仍输出 v1 格式，保持零破坏性。
- 修改 `pkg/secretbox/secretbox.go`：`Box.Seal/Open` 签名不变，内部委托 `Keyring`；`New` / `FromEnv` 复用密钥环构造与校验；保留 `GenerateMasterKey`。
- 新增 `pkg/secretbox/keyring_test.go`。

## 2. 验收命令与结果

| 命令 | 结果 |
|---|---|
| `gofmt -l "D:/Development Project/GO/OpenESB-p1-b"` | 无输出（PASS） |
| `go -C "D:/Development Project/GO/OpenESB-p1-b" test -count=1 ./...` | 全包 PASS |
| `go -C "D:/Development Project/GO/OpenESB-p1-b" vet ./...` | PASS |
| `go -C "D:/Development Project/GO/OpenESB-p1-b" build ./...` | PASS |

## 3. 用例矩阵

| 编号 | 用例 | 预期 | 结果 |
|---|---|---|---|
| TC-01 | `TestV1SingleKeyCompatibility` | 仅 `ESB_CREDENTIAL_KEY` 时 `Box.Seal` 输出无前缀 v1 base64，`Box.Open` / `FromEnv().Open` 可解；空串保持空串 | PASS |
| TC-02 | `TestKeyringV2FormatAndEnv` | `ESB_CREDENTIAL_KEYS` 首个为主密钥，输出 `v2:k1:<base64(nonce||ciphertext)>`，`Box` 与 `Keyring` 均可解 | PASS |
| TC-03 | `TestKeyringRotationAndV1Decryption` | 新密钥置首轮换后，新旧 kid 的 v2 与 v1 密文均可解；移除旧 kid 后旧 v2 密文显式报 `unknown credential key id` | PASS |
| TC-04 | `TestKeyringErrorPaths` | 未知 kid、空 kid、缺 payload、非法 base64、密文过短、篡改、无旧密钥时解 v1 均显式报错 | PASS |
| TC-05 | `TestNewKeyringRejectsMalformedSpecifications` | 无冒号、空 kid、重复 kid、非法/短密钥、空密钥环、nil Box 均拒绝 | PASS |
| TC-06 | `internal/admin` / `internal/syncproxy` 既有凭据用例 | `Box.Seal/Open` 兼容性无回退 | PASS |

## 4. 轮换约定

按设计第 4.3 节三步执行：新密钥置 `ESB_CREDENTIAL_KEYS` 首位并保留旧 kid → 重加密存量 `esb_service.auth_credential` → 确认无旧 kid 后移除旧密钥。解密失败显式报错，不会静默回退到旧密钥。
