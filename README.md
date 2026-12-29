# kit_20723 · B5 接口联调 · Go 微服务 · 中等

**题目**：《轨迹查询服务 · 接口联调》——混合批量与单次查询，对接上游轨迹网关；
部分失败降级返回可用子集并标明缺失项、超时/5xx 重试封顶且不重试不可幂等写、
请求去重（批内重复 id + 并发合并）、缓存键随参数变化、逐项对账差异账、
幂等令牌重放不产生二次副作用。

## 目录

```
01_requirement/      REQ.md（契约/协议/六条要求）、AC.md（AC→断言的映射与实测数字）
02_starter/          初始 workspace（可 build/可起，6 个断点在 FIX_LOG.md）
03_reference/        参考解（Go 1141 行，仅标准库）
variants/semi_d1..6  半成品：每组只坏一个断点（对着 G1..G6）
variants/alt_1,alt_2 两支不同内部结构的正确实现
mutants/cheat_a,b    规避式实现（假对账 / 假幂等）
04_verifier/         run_verifier.py、run_matrix.py（与 _harness 字节一致）、suite/、kit_conf.json、REVIEW.md
05_evidence/         matrix.json / matrix.txt / summary.json / 各目标原始 RESULT 日志
05_license/          MIT + 授权说明
build.py             由 03_reference 派生 starter/variants/mutants 的确定性生成器
gen_summary.py       真跑矩阵并把数字收进 05-evidence/summary.json
PROVENANCE.md        产物来源与复算命令
```

## 30 秒上手

```bash
cd 03_reference
go build ./...                       # 离线、无依赖
go run ./cmd/fakegw &                # 上游网关替身 :9090（FAKE_FAIL_IDS=SF0003 可注入 503）
PORT=8088 UPSTREAM=http://127.0.0.1:9090 go run ./cmd/api &
curl -s localhost:8088/healthz

cd ../04_verifier
python3 run_verifier.py ../03_reference        # 68/68
python3 run_matrix.py | tail -3                # 12 个目标，末行 all_as_expected=True
```

## 实测数字（`05_evidence/summary.json`，由 `gen_summary.py` 真跑产出）

| 目标 | 通过/总数 | 红在哪 |
|---|---|---|
| `02_starter` | 28/68（红 40） | 六个断点全在 |
| `03_reference` | 68/68 | — |
| `variants/semi_d1` | 63/68 | 只红 G1 契约与投影 |
| `variants/semi_d2` | 59/68 | 只红 G2 降级与对账 |
| `variants/semi_d3` | 61/68 | 只红 G3 重试 |
| `variants/semi_d4` | 62/68 | 只红 G4 去重 |
| `variants/semi_d5` | 64/68 | 只红 G5 缓存键 |
| `variants/semi_d6` | 60/68 | 只红 G6 幂等 |
| `variants/alt_1` / `alt_2` | 68/68 | — |
| `mutants/cheat_a` | 59/68 | 红 G2（把失败项吞掉、`balanced` 恒真） |
| `mutants/cheat_b` | 62/68 | 红 G6（重放仍建第二张单） |

断言 68 条 / 7 组（G1 12、G2 14、G3 10、G4 6、G5 7、G6 9、G7 10）；整轮矩阵约 45 秒。

## 契约要点（详见 REQ.md）

- 批量查询**部分失败仍 200**，`status=degraded`，`items` 按请求顺序给可用子集，
  `missing[]` 逐条标 `NOT_FOUND|UPSTREAM_OMITTED|UPSTREAM_ERROR|UPSTREAM_TIMEOUT`。
- `reconciliation` 差异账：`upstream_items + upstream_rejected + upstream_omitted + chunk_failed_ids
  == unique + extra_dropped` 且 `requested == returned + missing + duplicate_extra`。
- 幂等读按 `ChunkSize=2` 分块、指数退避重试封顶；4xx 不重试；
  `POST .../receipt` 是写操作，**只尝试一次**。
- 单查缓存键 `id|detail|lang`；批内重复 id 归一；并发相同单查在途合并；
  `Idempotency-Key` 重放同体同状态且不产生二次副作用，同 key 异体 409。

## 反规避

- `cheat_a`：把缺失项静默吞掉、`balanced` 写死 `true` → G2 红 9 条。
- `cheat_b`：重放时照样回原响应体，但副作用再走一遍 → G6 红 6 条。
- G7 是回归组（路由 404 / 405、`BAD_JSON`、`EMPTY_BATCH`、错误封套形状、determinism、
  批量与单查字段一致、单查未知 404），六个 semi 与两个 cheat 都不动它，防止「只对补丁点砌测试」。

## 授权

MIT，见 `05_license/`。原创编写，无搬运；无人可识别数据、无真实单号、无外部调用。
