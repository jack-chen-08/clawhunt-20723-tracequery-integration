# RUN_LOG（本包制作与实跑留痕）

- 2026-12-29T13:20+08:00 — 由同族题包 `third/batch54/kit_20726` 整包落到 `won/20723/pkg/`，
  并把 `kit_20726` 标签 rebrand 为 `kit_20723`（README / REQ / AC / REVIEW / gen_summary.pid）。
- 复跑排 flaky：`variants/semi_d3` 单独连跑 3 次得 60 / 61 / 60（红 8 / 7 / 8），
  差异只在 `G3_03_backoff_grows`（退避增长 ratio 断言，`gaps[1] >= gaps[0]*14/10`）——
  该断言对「固定退避缺陷」在调度抖动下偶发越过 1.4 阈值而翻绿。**不影响判定**：semi_d3 恒红
  （60 或 61 均 <68），reference/alt 恒 68/68，`all_as_expected` 恒 True，无串组。
- 2026-12-29T13:29+08:00 — `cd 04_verifier && python3 run_matrix.py`：12 目标逐跑，
  落盘 `05-evidence/matrix.json + matrix.txt`，`all_as_expected=True`。
  关键读数：starter 29/68；reference 68/68；semi_d1..d6 各红本组（5/9/8/6/4/8）无串组；
  alt_1 68/68、alt_2 68/68；cheat_a 红 G2（假对账）、cheat_b 红 G6（重放二次副作用）。
- 2026-12-29T13:30+08:00 — `python3 gen_summary.py`：复跑 43.4s，落盘 `05-evidence/summary.json`。
  注：starter 的 `G4_05_concurrent_singleflight` 在两次复跑间 ±1 浮动（28↔29/68），
  但 starter 恒为红，不影响「starter 必须至少红一条」的矩阵判据；pass 目标（reference/alt_1/alt_2）两跑均稳定 68/68。
- 2026-12-29T13:30+08:00 — 补 `05-evidence/local_env.txt`（go/python/uname/date）。
- 2026-12-29T13:31+08:00 — 补 `05_license/`（MIT LICENSE + 授权说明.md）、`PROVENANCE.md`、`RUN_LOG.md`。
- 2026-12-29T13:32+08:00 — 生成 `source-manifest.json` + `verify_sources.py`，`verify_sources.py` 全量校验 bad=0。
- 后续 — `git init` + 推公开仓（见 REPORT），precheck 见 `won/20723/` 下 post_solution.py 回包留痕。
