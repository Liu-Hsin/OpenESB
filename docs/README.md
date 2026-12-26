# OpenESB 文档索引

## 目录结构

| 目录 | 用途 |
|---|---|
| `requirements/` | 需求文档（业务目标、契约、功能清单、验收标准） |
| `development/` | 开发文档（架构设计、Agent 任务书、改造路线图） |
| `tests/` | 测试文档（端到端测试报告、自检报告、性能压测基线） |

## 文档版本规范

1. **只增不改**：后续新需求、新设计、新测试一律**新建文档**，不直接修改或覆盖已有版本文件，保证历史可追溯。
2. **命名格式**：`<主题>-vX.Y.md`，其中 `vX.Y` 为文档版本号（与代码版本可不同步递增）。
   - 例：`requirements-v2.0.md`、`requirements-v2.3.md`、`e2e-p0-full-flow-v1.0.md`、`e2e-p0-full-flow-v1.1.md`
3. **归类规则**：新需求进 `requirements/`，开发/设计/任务书进 `development/`，测试/自检/压测进 `tests/`。
4. **交叉引用**：文档中引用其他文档时使用相对仓库根路径（如 `docs/requirements/requirements-v2.0.md`），并带版本号。

## 当前文档清单

### 需求文档 `requirements/`
- [requirements-v2.0.md](requirements/requirements-v2.0.md) — 完整需求文档（v2.0）

### 开发文档 `development/`
- [agent-a-dev-v2.0.md](development/agent-a-dev-v2.0.md) — Agent A 同步转发引擎开发文档
- [agent-b-dev-v2.0.md](development/agent-b-dev-v2.0.md) — Agent B 双库与管理 API 开发文档
- [agent-c-dev-v2.0.md](development/agent-c-dev-v2.0.md) — Agent C Vue 管理界面开发文档
- [l1-roadmap-v1.0.md](development/l1-roadmap-v1.0.md) — L1 生产级一流改造路线图（设计稿）
- [l1-agent-a-dev-v1.0.md](development/l1-agent-a-dev-v1.0.md) — L1 开发者 A 任务书（限流 + 熔断）
- [l1-agent-b-dev-v1.0.md](development/l1-agent-b-dev-v1.0.md) — L1 开发者 B 任务书（共享幂等）

### 测试文档 `tests/`
- [unit-fix-v01-internal-retry-v1.0.md](tests/unit-fix-v01-internal-retry-v1.0.md) — V-01 内部重试端点未授权访问与目标地址注入修复单测报告
- [e2e-p0-full-flow-v1.0.md](tests/e2e-p0-full-flow-v1.0.md) — L1 P0 真库全流程端到端测试报告
- [v2-self-check-v2.1.md](tests/v2-self-check-v2.1.md) — v2 自检、500 并发压测基线与已知缺口
- [agent-a-selfcheck-v1.0.md](tests/agent-a-selfcheck-v1.0.md) — Agent A v1.0 异步队列阶段自检
- [agent-b-self-check-v1.0.md](tests/agent-b-self-check-v1.0.md) — Agent B v1.0 自检
- [agent-b-esb-v2-self-check-v2.0.md](tests/agent-b-esb-v2-self-check-v2.0.md) — Agent B v2.0 存储与管理 API 自检

---

English README: [../README_EN.md](../README_EN.md)
