# 04_verifier · 验收器

## 文件

| 文件 | 说明 |
|---|---|
| `run_verifier.py` | 从 `../_harness/` 原样复制；把目标目录拷到临时目录，注入 `suite/`，跑 `kit_conf.json` 的 `cmd`，解析 `RESULT <label> ok\|FAIL` 与末行 `TOTAL p/t`。**与 harness 字节一致（未改一行）** |
| `run_matrix.py` | 同上，跑 12 个目标：`pass` 目标必须全绿，`fail` 目标必须至少红一条；落 `../05-evidence/matrix.{json,txt}` |
| `kit_conf.json` | 只改这个：`lang=go`、`cmd=go test ./suite -v -count=1 -vet=off`、`suite_src/suite_dst=suite/suite_test.go`、`timeout=900`、`GOPROXY=off` |
| `suite/suite_test.go` | 68 条断言 / 7 组；自带 `httptest` 上游替身（不连外网、不 POST 外部地址） |
| `smoke.sh` | 只 GET 的冒烟：起 `cmd/fakegw` + `cmd/api`，看 `/healthz` 与单查 |

## 跑法

```bash
cd 04_verifier
python3 run_verifier.py ../03_reference        # 单目标：68/68
python3 run_matrix.py                          # 12 目标，末行 all_as_expected=True
cd .. && python3 gen_summary.py                # 再跑一遍并把实测数字写进 05-evidence/summary.json
```

## 断言协议（硬契约）

每条断言一行：`RESULT <label> ok` 或 `RESULT <label> FAIL`；失败原因另起一行 `DETAIL <label> ...`。
Go 测试本身**永远 PASS**（不用 `t.Errorf`），红绿只由 RESULT 行表达，末行 `TOTAL 68/68`。
label 形如 `G1_01_batch_three_items`，前缀 `G<N>_` 标识所属组。

## 组与缺陷对应（每组只对本组缺陷）

| 组 | 断句 | 条数 | 对应缺陷变体 |
|---|---|---|---|
| G1 | 契约与字段投影 | 12 | `semi_d1` |
| G2 | 降级 + 缺失项 + 逐项对账 | 14 | `semi_d2` |
| G3 | 重试封顶/退避/非幂等不重试 | 10 | `semi_d3` |
| G4 | 请求去重 | 6 | `semi_d4` |
| G5 | 缓存键随参数 | 7 | `semi_d5` |
| G6 | 幂等令牌重放 | 9 | `semi_d6` |
| G7 | 回归与反规避 | 10 | 无（由 `cheat_a/cheat_b` 打红） |

## 时间窗断言（防机器快慢影响）

- 重试用 `Retry{Attempts:4, Base:30ms, Max:120ms}`；断言 `gap0 ≥ 0.6×Base`、`gap1 ≥ 1.4×gap0`、
  每个 `gap ≤ 1.9×Max`。不比对精确毫秒。
- 缓存 TTL 用 250ms，到期断言 `sleep 300ms` 后再问上游。
- 需要"慢上游"的场景用 `Timeout=80ms` 配 `sleep 300ms`，保证判成超时而不是运气。

## 复算

`python3 run_matrix.py` 全轮约 45 秒（12 目标 × ~3.6 秒：`go test` 编译 + 68 条断言）。
