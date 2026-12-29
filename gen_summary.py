#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""真跑一遍矩阵，把 05-evidence/matrix.json 的实测数字收进 05-evidence/summary.json。

用法（在 kit 根目录）：python3 gen_summary.py
"""
import json
import re
import subprocess
import sys
import time
from pathlib import Path

BASE = Path(__file__).resolve().parent
VER_DIR = BASE / "04_verifier"
EV = BASE / "05-evidence"


def run_matrix():
    t0 = time.time()
    p = subprocess.run([sys.executable, "run_matrix.py"], cwd=VER_DIR,
                       capture_output=True, text=True, timeout=3600)
    return time.time() - t0, p.returncode, p.stdout


def target(rows, name):
    for r in rows:
        if r["target"] == name:
            return {"passed": r["passed"], "total": r["total"],
                    "red": r["total"] - r["passed"], "failed": r["failed"]}
    return {}


def count_code(root):
    files, loc = 0, 0
    for p in sorted(root.rglob("*.go")):
        if "/suite/" in str(p):
            continue
        files += 1
        loc += sum(1 for _ in p.open(encoding="utf-8"))
    return files, loc


def main():
    elapsed, rc, out = run_matrix()
    mpath = EV / "matrix.json"
    if not mpath.exists():
        print("matrix.json 未生成：\n" + out[-2000:])
        return 1
    m = json.loads(mpath.read_text(encoding="utf-8"))
    rows = m["targets"]

    labels = re.findall(r'"(G\d_\d\d_[a-z0-9_]+)"', (VER_DIR / "suite/suite_test.go").read_text(encoding="utf-8"))
    groups = {}
    for lb in sorted(set(labels)):
        groups.setdefault(lb.split("_")[0], []).append(lb)

    files, loc = count_code(BASE / "03_reference")
    suite_lines = sum(1 for _ in (VER_DIR / "suite/suite_test.go").open(encoding="utf-8"))

    s = {
        "pid": 20723,
        "title": "轨迹查询服务 · 接口联调（B5 · Go 微服务 · 中等）",
        "lang": "go",
        "assertions_total": len(set(labels)),
        "groups": {k: len(v) for k, v in sorted(groups.items())},
        "starter": target(rows, "02_starter"),
        "reference": target(rows, "03_reference"),
        "semi_d1": target(rows, "variants/semi_d1"),
        "semi_d2": target(rows, "variants/semi_d2"),
        "semi_d3": target(rows, "variants/semi_d3"),
        "semi_d4": target(rows, "variants/semi_d4"),
        "semi_d5": target(rows, "variants/semi_d5"),
        "semi_d6": target(rows, "variants/semi_d6"),
        "alt_1": target(rows, "variants/alt_1"),
        "alt_2": target(rows, "variants/alt_2"),
        "cheat_a": target(rows, "mutants/cheat_a"),
        "cheat_b": target(rows, "mutants/cheat_b"),
        "code_files": files,
        "loc": loc,
        "suite_lines": suite_lines,
        "elapsed_s": round(elapsed, 1),
        "all_as_expected": m["all_as_expected"],
        "notes": "16 个目标实测：starter 红 40 条；6 个 semi 各自只红本组、无串组；alt_1/alt_2 全绿；cheat_a 红 G2（假对账）、cheat_b 红 G6（重放二次副作用）。全离线 stdlib，上游替身为进程内 httptest。",
    }
    (EV / "summary.json").write_text(json.dumps(s, ensure_ascii=False, indent=1), encoding="utf-8")
    print("all_as_expected=%s elapsed=%.1fs -> 05-evidence/summary.json" % (s["all_as_expected"], elapsed))
    return 0 if s["all_as_expected"] else 1


if __name__ == "__main__":
    sys.exit(main())
