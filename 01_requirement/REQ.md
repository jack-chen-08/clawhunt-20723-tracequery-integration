# REQ · kit_20723 《轨迹查询服务 · 接口联调》（B5 / Go 微服务 / 中等）

## 1. 任务说明

你在维护一个「轨迹查询服务」（Go 微服务）。它对外提供**单次轨迹查询**与**混合批量查询**，
对内通过 HTTP 对接一台**上游轨迹网关**（第三方，行为不完全可靠）。现在服务已经能启动、
健康检查正常、能跑通「一个单号查一条轨迹」的主链路，但**接口联调**这一层是空的：
批量里部分单号查不到/上游限流时整批 502、重试没有退避也不封顶（还会重放非幂等写操作）、
批内重复单号与并发相同查询反复打上游、缓存键漏了参数导致 summary 与 full 串账、
幂等令牌形同虚设（重放会建第二张单）。

你的工作是把这个服务修到「接口契约 + 降级 + 重试 + 去重 + 缓存 + 幂等」六条都对上，
并保证回归不破。

## 2. 代码与运行

- 语言/环境：Go（本机 1.26.8，`go.mod` 声明 `go 1.22`），**离线、只用标准库**，
  禁止 `go get`，禁止引入任何第三方依赖。
- 模块：`example.com/tracequery`
  - `internal/trace`：服务本体（`NewHandler(cfg Config) http.Handler`）。
  - `cmd/api`：对外 API 进程（`PORT` 默认 8088，`UPSTREAM` 默认 `http://127.0.0.1:9090`）。
  - `cmd/fakegw`：**上游轨迹网关的本地替身**（默认 `:9090`，`FAKE_FAIL_IDS=SF0003` 可注入 503）。
- 启动：`go run ./cmd/fakegw` 与 `go run ./cmd/api`，再 `curl :8088/healthz`。
- 验收只跑进程内 `httptest`（不连外网、不 POST 任何外部地址）。

## 3. 接口契约

### 3.1 `GET /healthz`
`200 {"status":"ok"}`。

### 3.2 `POST /api/v1/traces/query`（混合批量查询）

请求体：

```json
{"tracking_ids":["SF0001","SF0002","SF0003"],"detail":"full","lang":"zh"}
```

| 字段 | 规则 |
|---|---|
| `tracking_ids` | 必填、非空；单号形态为「2 位大写字母 + 4 位数字」（如 `SF0001`）；单个请求最多 20 个 |
| `detail` | `summary` / `full`，缺省 `full`；`summary` 不带 `events` 字段 |
| `lang` | `zh` / `en`，缺省 `zh`；影响 `status_label` |

入参错误一律 4xx + 统一错误封套，**不调上游**：

| 情形 | 状态 | `error.code` |
|---|---|---|
| 请求体不是 JSON | 400 | `BAD_JSON` |
| `tracking_ids` 为空 | 400 | `EMPTY_BATCH` |
| 单号超过 20 个 | 413 | `BATCH_TOO_LARGE` |
| 单号形态非法 | 400 | `BAD_ARG` |
| `detail` 取值非法 | 400 | `BAD_DETAIL` |
| `lang` 取值非法 | 400 | `BAD_LANG` |

成功（含部分失败）响应，HTTP **恒为 200**：

```json
{
  "status": "ok" | "degraded",
  "degraded": false,
  "items": [ {"tracking_id":"SF0001","carrier":"SF","status":"in_transit",
              "status_label":"运输中","updated_at":"2026-12-20T08:00:00Z",
              "events":[{"at":"...","code":"PICKED","text":"..."}]} ],
  "missing": [ {"tracking_id":"SF0002","reason":"NOT_FOUND"} ],
  "duplicates": ["SF0001"],
  "reconciliation": { "...见 3.5..." }
}
```

- `items`：**按请求中首次出现的顺序**返回可用子集；重复单号只出现一次。
- `missing`：按请求顺序逐条列出缺失单号与原因，原因取值只有四种：
  `NOT_FOUND`（上游 reject）、`UPSTREAM_OMITTED`（上游既没给 item 也没 reject）、
  `UPSTREAM_ERROR`（该块上游 5xx/不可用，重试耗尽）、`UPSTREAM_TIMEOUT`（该块上游超时，重试耗尽）。
- `degraded`：`len(missing) > 0` 即 `true`，且 `status` 同步为 `degraded`；**不允许**把部分失败升级成 502。
- `duplicates`：请求里出现过多次的单号（按其首次重复的顺序去重列出）。

### 3.3 `GET /api/v1/traces/{tracking_id}?detail=&lang=`（单次查询）

- 成功直接返回 item 对象本身（字段与批量里的 item 完全一致）。
- 单号形态非法 → 400 `BAD_ARG`；上游 404 → 404 `NOT_FOUND`；上游 4xx（非 404）→ 原状态 + `UPSTREAM_REJECTED`；
  上游 5xx/不可用（重试耗尽）→ 502 `UPSTREAM_UNAVAILABLE`；上游超时（重试耗尽）→ 504 `UPSTREAM_TIMEOUT`。
- 只有成功响应进缓存；失败不缓存。

### 3.4 `POST /api/v1/traces/receipts`（回执登记，**不可幂等**的写操作）

请求体 `{"tracking_id":"SF0001","note":"揽收确认"}`，必须带 `Idempotency-Key` 头。

| 情形 | 状态 | `error.code` / 响应 |
|---|---|---|
| 缺令牌 | 400 | `IDEMPOTENCY_KEY_REQUIRED` |
| 首次 | 201 | 回执对象 `{"receipt_id":"RCP-000001","tracking_id":...,"key":...,"note":...,"upstream_id":...,"created_at":...}` |
| 同 key 同 body 重放 | 首次的**同一状态码**（201）+ 同一 body（逐字节相等），响应头 `Idempotent-Replay: true`，**不再产生副作用**（上游写只发生一次，回执只建一张） |
| 同 key 不同 body | 409 | `IDEMPOTENCY_CONFLICT` |
| 上游写失败 | 502/504 | 令牌**不得**记成成功；同 key 之后可再次尝试 |

### 3.5 逐项对账（`reconciliation`）

上游返回项数 ≠ 请求项数时必须给出差异账，字段：

| 字段 | 含义 |
|---|---|
| `requested` | 请求里列出的条数（含重复） |
| `unique` | 去重后应查条数 |
| `duplicate_extra` | `requested - unique` |
| `upstream_items` | 上游各次返回的 item 合计（含多给） |
| `upstream_rejected` | 上游 rejected 合计 |
| `upstream_omitted` | 上游既未给 item 也未 reject 的条数 |
| `chunk_failed_ids` | 因整块失败（5xx/超时）而缺失的条数 |
| `returned` / `missing` | 本响应 `items` / `missing` 条数 |
| `extra_dropped` | 上游多给（不在请求里）而被丢弃的条数 |
| `balanced` | `requested == returned + missing + duplicate_extra` |

恒等式（verifier 逐条核）：`upstream_items + upstream_rejected + upstream_omitted + chunk_failed_ids == unique + extra_dropped`。

### 3.6 上游轨迹网关协议（由 `cmd/fakegw` 复刻，verifier 用同协议的 `httptest` 替身）

- `POST {upstream}/trajectory/batch`：`{"ids":[...],"detail":"full|summary","lang":"zh|en"}`
  → 200 `{"items":[item...],"rejected":[{"tracking_id":"...","reason":"NOT_FOUND"}]}`；
  上游可能**静默省略**某些 id（既不给 item 也不给 rejected），也可能**多给**不在请求里的 item；
  忙时 503。
- `GET {upstream}/trajectory/{id}?detail=&lang=` → 200 item；404 未知；忙时 503；可能拖到超时。
- `POST {upstream}/trajectory/{id}/receipt` → 201 `{"receipt_id":"UP-RCP-000001"}`；**每调一次建一张单**（不可幂等，忙碌时 503）。

## 4. 六条联调要求（逐条可测）

1. **混合批量与单次查询**：两条路径的 item 字段/取值必须一致；`detail` 要真的透传给上游
   （`summary` 不带 `events`），入参校验与批量上限要生效。
2. **部分失败降级**：上游按 `ChunkSize`（默认 2）分块调用，**一块失败只影响这一块**；
   其余块照常返回；缺失项逐条标明原因；全失败也是 200 + `degraded` + 空 `items`。
3. **超时重试封顶 + 不重试不可幂等操作**：幂等读（批量/单查）5xx、网络错误、超时按
   指数退避重试，`Retry.Attempts` 封顶、单次间隔 `Retry.Max` 封顶；4xx **不重试**；
   `POST .../receipt` 是写操作，**无论 5xx 还是超时都只尝试一次**。
4. **请求去重**：批内重复 id 归一（上游只收到唯一 id）；N 个并发相同单查只打一次上游（在途合并）。
5. **缓存键随参数变化**：单查缓存键含 `id + detail + lang`，任一参数变化都要重新问上游；
   TTL 到期重新问；失败不缓存。
6. **幂等令牌**：见 3.4；重放必须逐字节同体同状态，且**不产生二次副作用**。

## 5. 验收

见 `01_requirement/AC.md`。verifier 断言 68 条、7 组，`04_verifier/suite/suite_test.go`。

## 6. 来源与授权

本 kit 为原创编写（非搬运），依赖仅 Go 标准库。授权见 `05_license/`（MIT）。
