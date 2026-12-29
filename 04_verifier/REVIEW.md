# REVIEW · kit_20723 自审（kit 作者视角，逐项过一遍硬契约）

日期 2026-12-29。审的是**实测**，不是稿面描述：所有数字来自 `05_evidence/matrix.json`。

## 一、硬契约逐条核

| 契约 | 结论 | 证据 |
|---|---|---|
| `run_verifier.py` / `run_matrix.py` 与 `_harness/` 原样一致 | 通过 | `cmp` 三层全等（见下"复算"） |
| 只改 `kit_conf.json` | 通过 | `kit_conf.json` 仅 lang/cmd/suite 路径/timeout/env |
| 断言 ≥40 条、分 ≥6 组 | 通过 | 68 条 / 7 组（12/14/10/6/7/9/10） |
| 每组只对本组缺陷、semi 不串组 | 通过 | 6 个 semi 的失败 label 组号 == 自身；其余组 0 红 |
| 末行 `TOTAL p/t` | 通过 | `ctest` 日志末行 `TOTAL 68/68` |
| starter 至少红 20 条 | 通过 | 40 红（28/68） |
| reference / alt_1 / alt_2 全绿 | 通过 | 68/68 ×3 |
| cheat_a / cheat_b 红 | 通过 | 59/68、62/68 |
| 离线、无 `go get`、只用标准库 | 通过 | `go.mod` 无 require；`go.sum` 不存在；`GOPROXY=off -mod=mod` 跑通 |
| 不 POST 外部地址 | 通过 | 上游替身是进程内 `httptest`；`smoke.sh` 只有 GET |

## 二、过程中抓到并修掉的问题（真实存在的，不是编的）

1. **D1 把 `detail` 拍成常量 → 顺手改了缓存键 → 串组**
   第一版 D1 在 `handleSingle` 里 `detail := DetailFull`，而缓存键是 `id+"|"+detail+"|"+lang`，
   于是 semi_d1 里 `G5_02_detail_changes_key` 也红了（G1 的缺陷打红 G5）。
   修法：D1 改成在 `upstreamSingle` 内部丢 `detail`（`detail = DetailFull`），
   缓存键仍用请求参数 —— 这样 G1 红、G5 绿，且缺陷语义仍是"detail 不透传"。
2. **G1 内部两个断言复用同一个单号 → semi_d5 串组**
   `G1_05`（full）与 `G1_06`（summary）都用 `SF0001`，D5 的键只含 id 时第二次命中旧缓存，
   G1_06 被 D5 打红。修法：G1_05→SF0001、G1_06→SF0004、G1_07→SF0005，互不复用。
3. **G6_07 用"失败 1 次"的替身 → semi_d3 串组**
   原写法 `receiptFailFirst=1`，D3（重试 8 次）在第二次尝试就成功，首请求返回 201 而不是 502。
   修法：替身加 `receiptFailAll` 开关，测试里显式开→关，首请求在 8 次重试下也必然 502。
4. **D4 的补丁锚点被 D1 吃掉**
   starter 要同时上 D1..D6：D1 改了 `upstreamSingle` 那行，D4 的 `s.flights.Do(...)` 块锚点跟着失效
   （build.py 报"锚点命中 0 次"并中止）。修法：D1 的补丁挪到 `upstream.go`，D4 的锚点原样保留；
   `build.py` 保留"锚点必须恰好命中 1 次"的断言，避免静默失配。
5. **G5_06「失败不缓存」的计数方式被 D3 污染**
   断言写成"上游恰好被调 2 次"时，D3 的 8 次重试会变成 16 次 → 串组。
   改为"该 id 上游调用次数 ≥2 且两次都 404"：既抓得住"失败被缓存"（会变成 1 次），又与重试次数无关。

## 三、反规避强度

- `cheat_a`（静默吞失败 + `balanced` 恒真）：G2 红 9 条，含 `G2_12` 之外的账目恒等式检查；
  G1/G3/G4/G5/G6/G7 全绿 → 说明"敷衍降级"只能在 G2 露馅，不会被别的组误伤，也不会溜过 G2。
- `cheat_b`（重放仍产生二次副作用）：G6 红 6 条（`G6_03` 副作用计数、`G6_05` 冲突、
  `G6_07` 令牌释放、`G6_08`、`G6_09`、`G6_06`），返回体仍逐字节相同 —— 专治"只看响应不看副作用"的验法。
- G7 回归组在 6 个 semi 与 2 个 cheat 下**全绿**，说明它是真正的回归护栏而不是缺陷复读机；
  同时它挡住"把路由/错误封套写坏去糊 G1"的走法。

## 四、残留风险（诚实列出）

1. 重试退避用时间窗下限判定（`gap0 ≥ 0.6×Base`）。极端负载下调度抖动会让 gap 偏大——偏大不失败，
   只有偏小才失败，所以对"零退避的作弊实现"仍能抓，但机器极慢时不影响判绿。
2. `G3_10`（超时重试封顶）在 D3 下要跑 8 次 × 60ms ≈ 0.5s，整轮矩阵 45s；再加重试次数仍可控。
3. 幂等令牌的"同 key 并发在途"语义（等首个完成再回放）实现了但**没有**断言覆盖
   （单线程测试足以表达重放语义；并发幂等留作难度上调的余量，已在 REQ 3.4 注明行为）。
4. 缓存只作用于单查路径，批量直查上游。这是有意的设计取舍（批量要按块降级、要账目），
   已在 REQ 3.2/3.6 与 AC-3 写清，避免"批量也得走缓存"的歧义。

## 五、复算

```bash
cd 04_verifier
cmp run_verifier.py ../../_harness/run_verifier.py && cmp run_matrix.py ../../_harness/run_matrix.py && echo same
python3 run_matrix.py | tail -3                 # all_as_expected=True
cd .. && python3 gen_summary.py                 # 刷新 05-evidence/summary.json
```
