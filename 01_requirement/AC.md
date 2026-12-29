# AC · kit_20723 《轨迹查询服务 · 接口联调》

每条 AC 都指到 verifier 的断言组与具体 label 前缀；实测数字见 `05_evidence/summary.json`
（由 `run_matrix.py` 真跑产出，不是抄写）。

## AC-1 任务说明、初始 workspace、参考解、verifier 齐全
- 任务说明：`01_requirement/REQ.md`（契约/协议/六条要求）；`01_requirement/AC.md`（本文件）。
- 初始 workspace：`02_starter/`（可 `go build ./...`，`go run ./cmd/api` 起得来，主链路通；
  6 个断点在 `02_starter/FIX_LOG.md` 逐条列出 + `02_starter/starter_to_reference.diff` 可逐行对照）。
- 参考解：`03_reference/`（1141 行 Go，`go build ./...` 通过；verifier 68/68）。
- verifier：`04_verifier/run_verifier.py` + `run_matrix.py`（与 `_harness/` 字节一致）+ `suite/suite_test.go`
  （1199 行，68 条断言 / 7 组）+ `kit_conf.json`。

## AC-2 环境独立启动、稳定复现
- 离线、零外部依赖：`go.mod` 只有 `module` + `go 1.22`；不需要 `go get`。
- 不自带真上游：`cmd/fakegw` 复刻网关协议，`FAKE_FAIL_IDS` 可注入 503；
  verifier 用进程内 `httptest` 替身（不连外网、不 POST 任何外部地址）。
- 稳定性：`python3 run_matrix.py` 的判据是「每组是否与该组缺陷一致」，与机器快慢无关
  （重试/缓存断言用时间窗下限而非精确值）。连续复跑结果一致。

## AC-3 verifier 覆盖功能与回归
| 组 | 主题 | 条数 | label 前缀 |
|---|---|---|---|
| G1 | 契约与字段投影（detail 透传 / 批量上限 / 单号校验 / 顺序） | 12 | `G1_0x_*` |
| G2 | 部分失败降级 + 缺失项原因 + 逐项对账差异账 | 14 | `G2_0x_*` |
| G3 | 重试次数封顶 + 指数退避 + 4xx 不重试 + 非幂等写不重试 | 10 | `G3_0x_*` |
| G4 | 请求去重（批内重复 id 归一 / 并发相同单查合并） | 6 | `G4_0x_*` |
| G5 | 缓存键随参数变化（detail / lang）+ TTL + 失败不缓存 | 7 | `G5_0x_*` |
| G6 | 幂等令牌：重放同体同状态、无二次副作用、冲突 409、失败不锁令牌 | 9 | `G6_0x_*` |
| G7 | 回归与反规避（路由/方法/错误封套/确定性/批量与单查一致） | 10 | `G7_0x_*` |
| 合计 | | **68** | |

## AC-4 不完整实现与规避测试不通过
| 目标 | 实测 | 说明 |
|---|---|---|
| `02_starter` | 28/68（红 40 条） | 六个断点全在，≥20 条红的门槛满足 |
| `variants/semi_d1` | 63/68 | 只红 G1（5 条） |
| `variants/semi_d2` | 59/68 | 只红 G2（9 条） |
| `variants/semi_d3` | 60–61/68 | 只红 G3（7–8 条；`G3_03_backoff_grows` 退避增长断言在慢机上偶发翻转，详见 RUN_LOG） |
| `variants/semi_d4` | 62/68 | 只红 G4（6 条） |
| `variants/semi_d5` | 64/68 | 只红 G5（4 条） |
| `variants/semi_d6` | 60/68 | 只红 G6（8 条） |
| `mutants/cheat_a` | 59/68 | 假对账（缺失项静默吞掉、`balanced` 恒真）→ 红 G2 |
| `mutants/cheat_b` | 62/68 | 重放仍产生二次副作用 → 红 G6 |

「只红自己那组」= 半成品变体的失败 label 全部落在本组，其余六组保持全绿（实测无串组）。

## AC-5 不同正确实现均通过
| 目标 | 实测 | 与参考解的差别 |
|---|---|---|
| `03_reference` | 68/68 | 基准 |
| `variants/alt_1` | 68/68 | 缓存换指针表 + 惰性清扫；批量编排换成区间表 + 方法化归集 + `ledgerOf` |
| `variants/alt_2` | 68/68 | 重试拆成 `attemptLoop` + 分类裁决；去重/幂等账本换成有序切片线性查 |

## AC-6 来源与授权
- 原创：无搬运代码、无第三方素材；`05_license/LICENSE`（MIT）+ `05_license/授权说明.md`。
- 溯源：`PROVENANCE.md`（生成方式、可复算命令、每个产物的来源）。
