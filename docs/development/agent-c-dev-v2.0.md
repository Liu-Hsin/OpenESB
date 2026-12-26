# Agent C 开发文档 · Vue 管理界面

| 项目 | 内容 |
|---|---|
| 文档版本 | v2.0（同步 v2.1 三进程拆分架构） |
| 目标读者 | Agent C |
| 开发语言 | TypeScript + Vue 3 + Vite |
| 需求依据 | `docs/requirements/requirements-v2.0.md`（第 4、6.3、7.2 节） |
| 职责范围 | 系统管理、服务配置、调用日志查询与详情、手动重试、概览仪表盘；默认走 `esb-web` 同源 `/api` 反代，`VITE_API_BASE` 仅用于外置静态托管 |

---

## 1. 任务目标与边界

### 1.1 你要交付什么

一套 Vue 3 单页应用，构建产物输出到 `web/dist/`，由独立的 `cmd/esb-web` 静态服务托管（默认 `:8082`），与管理后端 `esb-admin`（默认 `:8081`）分进程部署。运维人员通过它完成系统与服务配置维护、调用报文审计查询以及失败记录手动重试。

### 1.2 严格禁止（Do NOT）

- 禁止修改任何 Go 代码、`docs/` 文档或 `pkg/` 目录
- 禁止直连 SQLite / MySQL，所有数据必须经 `/api` 管理接口获取
- 禁止自行实现转发逻辑或请求头校验
- 禁止在前端硬编码管理员密钥、数据库凭据或目标系统地址

### 1.3 目录与产物约定

```
web/                           # Agent C 负责（唯一允许写入的目录）
  package.json
  vite.config.ts               # base: '/'，build.outDir: 'dist'
  index.html
  src/
    main.ts
    App.vue                    # 布局 + 侧边导航
    router/index.ts            # /systems /services /logs /dashboard
    api/client.ts              # 统一 fetch 封装、VITE_API_BASE 基址、错误提示
    api/types.ts               # 与 docs/requirements/requirements-v2.0.md 第 5 节一致的 TS 类型
    views/
      DashboardView.vue        # 概览仪表盘（P1）
      SystemsView.vue          # 系统管理
      ServicesView.vue         # 服务配置
      LogsView.vue             # 调用日志列表
    components/
      SystemFormDialog.vue
      ServiceFormDialog.vue
      LogDetailDrawer.vue      # 全量报文与 JSON 头分栏展示
      JsonViewer.vue           # JSON 格式化展示
    styles/
  dist/                        # 构建产物，由 cmd/esb-web 托管；不入库（.gitignore）
```

---

## 2. 后端 API 契约（只读依赖）

`api/client.ts` 从 `import.meta.env.VITE_API_BASE` 读取 API 基址（默认空字符串，即同源 `/api`）。`esb-web` 已内置 `/api` 同源反向代理，默认转发到 `http://127.0.0.1:8081`（`ESB_ADMIN_UPSTREAM` 可覆盖，`off` 关闭），因此默认三进程部署无需 CORS，也无需设置 `VITE_API_BASE`。仅当把静态产物放到不经过 `esb-web` 的其他域名或网关时，才在构建期设置 `VITE_API_BASE=http://<admin-host>:8081`。

所有接口均以 `/api` 为前缀，返回 `application/json`。

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/systems` | 返回 `{"items": System[]}` |
| POST | `/api/systems` | 新增系统，body 不含 id |
| PUT | `/api/systems/{id}` | 更新系统 |
| DELETE | `/api/systems/{id}` | 删除系统（有服务引用时 409） |
| GET | `/api/services?system_id=` | 返回 `{"items": Service[]}` |
| POST | `/api/services` | 新增服务 |
| PUT | `/api/services/{id}` | 更新服务 |
| DELETE | `/api/services/{id}` | 删除服务 |
| GET | `/api/logs?start_time=&end_time=&system_name=&service_id=&request_id=&esb_status=&page=&page_size=` | 返回 `{"items": CallLog[], "total": number}` |
| GET | `/api/logs/{id}` | 返回完整 `CallLog` |
| POST | `/api/logs/{id}/retry` | 手动重试，返回新 `CallLog` |
| GET | `/healthz` | 健康检查 |

### TypeScript 类型（与 `pkg/esb` 对齐）

```ts
export interface System {
  id: number
  system_code: string   // 系统简称 -> /Esb/Service/{code}
  system_name: string   // X-ESB-System-Name
  description: string
  enabled: boolean
  created_at: number
  updated_at: number
}

export interface Service {
  id: number
  system_id: number
  service_id: string    // X-ESB-Service-Id
  service_name: string
  target_url: string
  http_method: string
  timeout_ms: number
  transform_rule_json: string
  enabled: boolean
  allow_private_target: boolean
  created_at: number
  updated_at: number
}

export interface CallLog {
  id: number
  request_id: string
  system_name: string
  service_id: string
  src_path: string
  target_url: string
  http_method: string
  req_headers_json: Record<string, string>
  req_params_json: Record<string, string[]>
  req_body: string
  resp_headers_json: Record<string, string> | null
  resp_body: string
  resp_status: number
  esb_status: 'OK' | 'REJECTED' | 'UPSTREAM_ERROR' | 'TIMEOUT'
  duration_ms: number
  error_msg: string
  retry_of_request_id: string | null
  attempt_no: number
  created_at: number | string
}
```

---

## 3. 页面功能需求

### 3.1 系统管理页（`/systems`）

- 列表展示：系统简称、系统名称、描述、启用状态、更新时间
- 新增/编辑弹窗：填写 `system_code`、`system_name`、`description`、`enabled`
- **入口地址即时预览**：输入系统简称后实时展示 `http://<当前主机>/Esb/Service/{system_code}` 与所需请求头示例
- 启停开关与删除（删除前二次确认，409 时提示「该系统下仍有服务配置」）

### 3.2 服务配置页（`/services`）

- 顶部按系统筛选，列表展示：所属系统、服务编号、服务名称、目标地址、超时、启用状态
- 新增/编辑弹窗字段：`system_id`、`service_id`、`service_name`、`target_url`、`http_method`、`timeout_ms`、`transform_rule_json`、`enabled`、`allow_private_target`
- 默认严格 SSRF 防护拒绝私有网段；仅可在服务配置中显式授权该服务访问 RFC1918 / IPv6 ULA 私有网段，localhost、链路本地与元数据地址仍拒绝
- `target_url` 前端校验 http/https 格式；`transform_rule_json` 非空时校验 JSON 合法性
- 展示调用示例（curl 片段），含 `X-ESB-System-Name`、`X-ESB-Request-Id`、`X-ESB-Service-Id` 三个头

### 3.3 调用日志列表（`/logs`）

- 筛选条件：时间范围、系统名称、服务编号、`request_id`、`esb_status`
- 表格列：时间、`request_id`、系统名、服务编号、目标地址、`esb_status`、`resp_status`、`duration_ms`、重试次数
- 分页（默认 20 条/页）
- 状态标签着色：`OK` 绿色、`REJECTED` 灰色、`UPSTREAM_ERROR` / `TIMEOUT` 红色
- 点击行打开详情抽屉；失败记录显示「手动重试」按钮

### 3.4 调用详情抽屉（`LogDetailDrawer.vue`）

分栏或 Tab 展示：
- **基本信息**：`request_id`、系统名、服务编号、源路径、目标地址、状态码、耗时、错误原因、`retry_of_request_id`、`attempt_no`
- **请求**：请求头 JSON（格式化高亮）、请求参数 JSON、请求报文（文本/ base64 标记）
- **响应**：响应头 JSON、响应报文
- 报文超长时支持折叠与复制按钮；JSON 解析失败时降级为原始文本展示

### 3.5 手动重试

- 仅 `esb_status` 非 `OK` 的记录显示按钮，点击后二次确认弹窗：「重试将按原始请求再次调用目标接口，可能产生重复业务副作用，是否继续？」
- 确认后调用 `POST /api/logs/{id}/retry`，成功后提示新 `request_id` 并提供「查看新记录」跳转
- 失败时展示后端错误消息，不自动重复点击

### 3.6 概览仪表盘（P1，`/dashboard`）

- 调用总量、成功率、平均耗时、失败数
- 近 24 小时调用趋势与状态分布（可基于 `/api/logs` 聚合，无需新增后端接口）

---

## 4. 交互与工程约定

- `api/client.ts` 统一封装 `fetch`：设置 `Content-Type`、解析错误码、超时 30s、全局错误 Toast
- 所有表单提交防重复点击（loading 状态）
- 时间展示统一本地化格式，列表支持刷新按钮
- 路由使用 `history` 模式；`cmd/esb-web` 已对不存在的静态路径回退 `index.html`（SPA 深链不 404），并防目录穿越
- 构建命令：`npm ci && npm run build`，产物必须落在 `web/dist/`，含 `index.html` 与静态资源；默认留空 `VITE_API_BASE` 由 `esb-web` 反代 `/api`，仅外置静态托管时构建前设置 `VITE_API_BASE`
- 静态资源环境变量：`ESB_WEB_ADDR`（默认 `:8082`）、`ESB_WEB_DIR`（默认 `./web/dist`）
- 不引入重型 UI 库也可；若引入，需保证产物可离线静态托管（无外网 CDN 依赖）

---

## 5. 测试与验收

| 项目 | 验收方式 |
|---|---|
| 类型检查与构建 | `npm run build` 成功，`web/dist/index.html` 存在且资源路径正确 |
| 系统管理 | 新增系统后列表可见，入口预览地址正确，启停与删除生效 |
| 服务配置 | 新增服务并绑定系统，配置 B 地址后前端校验通过 |
| 日志查询 | 按条件筛选与分页正确，详情抽屉完整展示 JSON 头、参数与报文 |
| 手动重试 | 失败记录二次确认后重试成功，展示新记录并关联原 `request_id` |
| 静态托管联调 | `esb-web` 托管后直接刷新 `/logs`、`/systems` 等深链不 404 |
| 同源反代联调 | 经 `esb-web` 访问页面时 `/api/*` 正确转发 `esb-admin`；admin 宕机返回 502 `ESB_50202` JSON，静态页面仍可打开 |

---

## 6. 验收标准（Done 定义）

- [x] 仅修改 `web/` 目录，未触碰任何 Go 代码与文档
- [x] `npm run build` 通过，`web/dist/` 产物完整（含 `vue-tsc -b` 类型检查）
- [x] 上述功能验收通过，与 Agent B 管理 API 联调无误
- [x] 独立三进程部署下 API 基址开箱即用（`esb-web` 内置 `/api` 同源反代，`ESB_ADMIN_UPSTREAM` 默认 `http://127.0.0.1:8081`）
- [ ] 自检报告：页面清单、API 依赖、已知限制

> 后续不要修改 Go 代码或 `docs/`；集成由项目负责人完成。
