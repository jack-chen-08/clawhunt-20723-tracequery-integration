# PROVENANCE（来源与复现）

## 来源

- 本题包为**原创编写**（非搬运、非反编译、非第三方模板），域名为「轨迹查询服务 · 接口联调」。
- 语言 Go，依赖**仅标准库**（`go.mod` 声明 `go 1.22`，本机实测 `go 1.26.8`）；无 `go get`、无第三方模块。
- 上游轨迹网关用进程内 `httptest` 替身复刻（`04_verifier/suite/suite_test.go`），验收不连外网。

## 复现命令

```bash
cd 04_verifier
python3 run_matrix.py        # 12 个目标逐跑，落盘 ../05-evidence/matrix.json + matrix.txt
cd ..
python3 gen_summary.py       # 复跑并汇总，落盘 ../05-evidence/summary.json
```

预期：`all_as_expected=True`；`03_reference` 与 `variants/alt_1`、`variants/alt_2` 全绿（68/68），
`02_starter` 与 `variants/semi_d1..d6`、`mutants/cheat_a`、`mutants/cheat_b` 至少红一条。

## 授权

见 `05_license/`（MIT）。原作者：荧光智能。
