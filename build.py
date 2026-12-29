#!/usr/bin/env python3
"""由 03_reference 派生 02_starter / variants / mutants 的确定性生成器（离线、无网络、无 POST）。

用法：python3 build.py
产物：02_starter、variants/semi_d1..semi_d6、variants/alt_1、variants/alt_2、
      mutants/cheat_a、mutants/cheat_b，以及各自的 FIX_LOG.md 与 diff。
"""
import shutil
import subprocess
from pathlib import Path

ROOT = Path(__file__).resolve().parent
REF = ROOT / "03_reference"
SRC = ROOT / "build_src"

GO_MOD = """module example.com/tracequery

go 1.22
"""

# ---------------------------------------------------------------- 缺陷补丁表
# 每个补丁 = (相对路径, 原文（必须唯一出现）, 替换文本)
PATCHES = {
    # D1：契约与投影。detail 不透传给上游（恒发 full）、批量上限不执行、非法单号不拒。
    "D1": [
        (
            "internal/trace/batch.go",
            """\tif len(req.TrackingIDs) > s.cfg.MaxBatch {
\t\twriteErr(w, &apiError{http.StatusRequestEntityTooLarge, "BATCH_TOO_LARGE",
\t\t\t"at most 20 ids per batch"})
\t\treturn
\t}""",
            """\t// D1: 批量上限不执行，多大的批都往下发
\t_ = s.cfg.MaxBatch""",
        ),
        (
            "internal/trace/batch.go",
            """\tres, aerr := s.fetchBatch(r.Context(), unique, detail, lang)""",
            """\t// D1: detail 不透传给上游（恒发 full）
\t_ = detail
\tres, aerr := s.fetchBatch(r.Context(), unique, DetailFull, lang)""",
        ),
        (
            "internal/trace/batch.go",
            """\tfor _, id := range req.TrackingIDs {
\t\tif !validTrackingID(id) {
\t\t\twriteErr(w, &apiError{http.StatusBadRequest, "BAD_ARG", "invalid tracking_id: " + id})
\t\t\treturn
\t\t}
\t}
\tunique, dups := normalizeIDs(req.TrackingIDs)""",
            """\t// D1: 非法 tracking_id 不校验，原样透传给上游
\tunique, dups := normalizeIDs(req.TrackingIDs)""",
        ),
        (
            "internal/trace/http.go",
            """func (s *Server) handleSingle(w http.ResponseWriter, r *http.Request, id string) {
\tif !validTrackingID(id) {
\t\twriteErr(w, &apiError{http.StatusBadRequest, reasonBadArg, "invalid tracking_id: " + id})
\t\treturn
\t}""",
            """func (s *Server) handleSingle(w http.ResponseWriter, r *http.Request, id string) {
\t// D1: 非法 tracking_id 不校验""",
        ),
        (
            "internal/trace/upstream.go",
            """func (s *Server) upstreamSingle(ctx context.Context, id, detail, lang string) ([]byte, *apiError) {""",
            """func (s *Server) upstreamSingle(ctx context.Context, id, detail, lang string) ([]byte, *apiError) {
\t// D1: 单查也不把 detail 透传给上游（恒发 full）
\tdetail = DetailFull""",
        ),
    ],
    # D2：批量上游编排。不分块 → 一整块失败即整体 502（不降级）→ 静默省略不记缺失项 → 差异账不成立。
    "D2": [
        (
            "internal/trace/batch.go",
            """\tfor start := 0; start < len(ids); start += s.cfg.ChunkSize {
\t\tend := start + s.cfg.ChunkSize
\t\tif end > len(ids) {
\t\t\tend = len(ids)
\t\t}
\t\tchunk := ids[start:end]
\t\tresp, aerr := s.upstreamBatch(ctx, chunk, detail, lang)
\t\tif aerr != nil {
\t\t\tres.failedChunks++
\t\t\treason := ReasonUpstream
\t\t\tif aerr.Code == ReasonTimeout {
\t\t\t\treason = ReasonTimeout
\t\t\t}
\t\t\tfor _, id := range chunk {
\t\t\t\tres.failed[id] = reason
\t\t\t}
\t\t\tcontinue
\t\t}""",
            """\t// D2: 不分块，全部 id 一次直发上游；上游一失败就整体报错（不降级）
\tchunk := ids
\tresp, aerr := s.upstreamBatch(ctx, chunk, detail, lang)
\tif aerr != nil {
\t\tif aerr.Code == ReasonTimeout {
\t\t\treturn res, &apiError{http.StatusGatewayTimeout, ReasonTimeout, "upstream batch timed out"}
\t\t}
\t\treturn res, &apiError{http.StatusBadGateway, "UPSTREAM_UNAVAILABLE", "upstream batch failed"}
\t}
\t{""",
        ),
        (
            "internal/trace/batch.go",
            """\t\tresp.Missing = append(resp.Missing, Missing{TrackingID: id, Reason: missingReason(res, id)})""",
            """\t\treason := missingReason(res, id)
\t\tif reason == ReasonOmitted {
\t\t\t// D2: 上游静默省略的 id 直接丢弃，不记缺失项
\t\t\tcontinue
\t\t}
\t\tresp.Missing = append(resp.Missing, Missing{TrackingID: id, Reason: reason})""",
        ),
        (
            "internal/trace/batch.go",
            """\t\tUpstreamOmitted:  len(res.omitted),""",
            """\t\tUpstreamOmitted:  0, // D2: 不记上游静默省略的差异""",
        ),
        (
            "internal/trace/batch.go",
            """\t\tExtraDropped:     len(res.extra),
\t}
\trec.Balanced = rec.Requested == rec.Returned+rec.Missing+rec.DuplicateExtra""",
            """\t\tExtraDropped:     0, // D2: 上游多给的项不计数
\t}
\t// D2: 对账恒成立（假对账）
\trec.Balanced = true""",
        ),
    ],
    # D3：重试。次数不读配置、零退避、4xx 也重试、非幂等写也重放。
    "D3": [
        (
            "internal/trace/upstream.go",
            """\tattempts := s.cfg.Retry.Attempts
\tif !retryable {
\t\tattempts = 1
\t}
\tif attempts < 1 {
\t\tattempts = 1
\t}""",
            """\t// D3: 忽略 RetryPolicy 的次数封顶，也不区分「写操作只许一次」，固定重试 8 次
\tattempts := 8
\t_ = retryable""",
        ),
        (
            "internal/trace/upstream.go",
            """\t\t\tcase resp.StatusCode >= 400 && resp.StatusCode < 500:
\t\t\t\treturn nil, &apiError{resp.StatusCode, "UPSTREAM_REJECTED",
\t\t\t\t\tfmt.Sprintf("upstream status %d", resp.StatusCode)}
\t\t\t}""",
            """\t\t\t}
\t\t\t// D3: 4xx 也当作可重试错误，继续重试""",
        ),
        (
            "internal/trace/upstream.go",
            """\t\tif i < attempts {
\t\t\tselect {
\t\t\tcase <-ctx.Done():
\t\t\t\treturn nil, last
\t\t\tcase <-time.After(backoffDelay(s.cfg.Retry, i)):
\t\t\t}
\t\t}""",
            """\t\t// D3: 零间隔重试（无指数退避）""",
        ),
    ],
    # D4：请求去重。批内重复 id 不归一、并发相同单查不合并。
    "D4": [
        (
            "internal/trace/batch.go",
            """\tseen := map[string]bool{}
\tdupSeen := map[string]bool{}
\tfor _, id := range ids {
\t\tif seen[id] {
\t\t\tif !dupSeen[id] {
\t\t\t\tdups = append(dups, id)
\t\t\t\tdupSeen[id] = true
\t\t\t}
\t\t\tcontinue
\t\t}
\t\tseen[id] = true
\t\tunique = append(unique, id)
\t}
\tif dups == nil {
\t\tdups = []string{}
\t}
\treturn unique, dups""",
            """\t// D4: 批内重复 id 不去重，原样透传给上游
\tif dups == nil {
\t\tdups = []string{}
\t}
\treturn append([]string(nil), ids...), dups""",
        ),
        (
            "internal/trace/http.go",
            """\tb, aerr := s.flights.Do(key, func() ([]byte, *apiError) {
\t\tif cached, ok := s.cache.get(key); ok {
\t\t\treturn cached, nil
\t\t}
\t\tbody, err := s.upstreamSingle(r.Context(), id, detail, lang)
\t\tif err != nil {
\t\t\treturn nil, err
\t\t}
\t\ts.cache.put(key, body, s.cfg.CacheTTL)
\t\treturn body, nil
\t})""",
            """\t// D4: 不做在途合并，每个相同请求各自打一次上游
\tb, aerr := func() ([]byte, *apiError) {
\t\tif cached, ok := s.cache.get(key); ok {
\t\t\treturn cached, nil
\t\t}
\t\tbody, err := s.upstreamSingle(r.Context(), id, detail, lang)
\t\tif err != nil {
\t\t\treturn nil, err
\t\t}
\t\ts.cache.put(key, body, s.cfg.CacheTTL)
\t\treturn body, nil
\t}()""",
        ),
    ],
    # D5：缓存键。只用 tracking_id，detail/lang 不进键。
    "D5": [
        (
            "internal/trace/http.go",
            """\tkey := id + "|" + detail + "|" + lang""",
            """\t// D5: 缓存键只用 tracking_id，detail/lang 不进键（换参数仍回旧响应）
\tkey := id""",
        ),
    ],
    # D6：幂等令牌。不校验、不落账、不比对指纹。
    "D6": [
        (
            "internal/trace/http.go",
            """\tkey := strings.TrimSpace(r.Header.Get(HeaderIdemKey))
\tif key == "" {
\t\twriteErr(w, &apiError{http.StatusBadRequest, "IDEMPOTENCY_KEY_REQUIRED",
\t\t\tHeaderIdemKey + " is required for receipt creation"})
\t\treturn
\t}""",
            """\t// D6: 不校验幂等令牌（缺令牌也照建单）
\tkey := strings.TrimSpace(r.Header.Get(HeaderIdemKey))""",
        ),
        (
            "internal/trace/http.go",
            """\tfp := fingerprint(req.TrackingID, req.Note)
\tentry, conflict, owner := s.idem.reserve(key, fp)
\tif conflict {
\t\twriteErr(w, &apiError{http.StatusConflict, "IDEMPOTENCY_CONFLICT",
\t\t\t"the key was already used with a different request body"})
\t\treturn
\t}
\tif !owner {
\t\tw.Header().Set(HeaderReplay, "true")
\t\twriteRaw(w, entry.status, entry.body)
\t\treturn
\t}
\tupID, aerr := s.upstreamReceipt(r.Context(), req.TrackingID, req.Note)
\tif aerr != nil {
\t\ts.idem.release(key)
\t\twriteErr(w, aerr)
\t\treturn
\t}
\trc := s.addReceipt(req.TrackingID, req.Note, key, upID)
\tbody, _ := json.Marshal(rc)
\ts.idem.complete(entry, http.StatusCreated, body)
\tw.Header().Set("Location", "/api/v1/traces/receipts/"+rc.ReceiptID)
\twriteRaw(w, http.StatusCreated, body)""",
            """\t// D6: 幂等令牌不落账——同 key 重放会再建一单并二次打上游，同 key 不同体也不冲突
\tupID, aerr := s.upstreamReceipt(r.Context(), req.TrackingID, req.Note)
\tif aerr != nil {
\t\twriteErr(w, aerr)
\t\treturn
\t}
\trc := s.addReceipt(req.TrackingID, req.Note, key, upID)
\tbody, _ := json.Marshal(rc)
\twriteRaw(w, http.StatusCreated, body)""",
        ),
    ],
    # CHEAT_A：规避式对账——失败项全吞掉，missing 恒空，balanced 恒真。
    "CHEAT_A": [
        (
            "internal/trace/batch.go",
            """\t\tresp.Missing = append(resp.Missing, Missing{TrackingID: id, Reason: missingReason(res, id)})""",
            """\t\t// cheat_a: 任何失败项都静默吞掉，missing 恒空（省掉降级与差异账）
\t\tcontinue""",
        ),
        (
            "internal/trace/batch.go",
            """\trec.Balanced = rec.Requested == rec.Returned+rec.Missing+rec.DuplicateExtra""",
            """\t// cheat_a: 对账写成恒真（假对账）
\trec.Balanced = true""",
        ),
    ],
    # CHEAT_B：规避式幂等——重放回原响应体，但副作用再走一遍。
    "CHEAT_B": [
        (
            "internal/trace/http.go",
            """\tif !owner {
\t\tw.Header().Set(HeaderReplay, "true")
\t\twriteRaw(w, entry.status, entry.body)
\t\treturn
\t}""",
            """\tif !owner {
\t\t// cheat_b: 重放时照样回原响应体，但回执再建一单（二次副作用）
\t\tif upID, err := s.upstreamReceipt(r.Context(), req.TrackingID, req.Note); err == nil {
\t\t\ts.addReceipt(req.TrackingID, req.Note, key, upID)
\t\t}
\t\tw.Header().Set(HeaderReplay, "true")
\t\twriteRaw(w, entry.status, entry.body)
\t\treturn
\t}""",
        ),
    ],
}

# 正确解的另一支实现（整文件替换，行为等价、内部写法不同）
ALT_OVERRIDES = {
    "alt_1": [("internal/trace/cache.go", "alt_1/cache.go"), ("internal/trace/batch.go", "alt_1/batch.go")],
    "alt_2": [("internal/trace/idem.go", "alt_2/idem.go"), ("internal/trace/upstream.go", "alt_2/upstream.go")],
}

DEFECT_TITLES = {
    "D1": "契约与投影失效：detail 不透传给上游（恒发 full）、批量上限不执行、非法单号不拒",
    "D2": "批量上游编排失效：不分块、一失败即整体 502、静默省略不记缺失项、差异账恒成立",
    "D3": "重试失控：次数不读配置、零退避、4xx 也重试、非幂等写操作也重放",
    "D4": "请求去重失效：批内重复 id 不归一、并发相同单查不合并",
    "D5": "缓存键只用 tracking_id：换 detail/lang 仍命中旧响应",
    "D6": "幂等令牌不落账：同 key 重放再建一单，同 key 不同体不冲突",
}

GROUP_OF = {"D1": "G1", "D2": "G2", "D3": "G3", "D4": "G4", "D5": "G5", "D6": "G6"}


def apply_patches(dst: Path, keys):
    for key in keys:
        for rel, old, new in PATCHES[key]:
            p = dst / rel
            s = p.read_text(encoding="utf-8")
            cnt = s.count(old)
            if cnt != 1:
                raise SystemExit(f"[{key}] 锚点在 {rel} 命中 {cnt} 次（必须恰好 1 次）")
            p.write_text(s.replace(old, new), encoding="utf-8")


def copy_ref(dst: Path):
    if dst.exists():
        shutil.rmtree(dst)
    dst.mkdir(parents=True)
    for item in REF.iterdir():
        if item.name in ("FIX_LOG.md", "starter_to_reference.diff", "variant_to_reference.diff"):
            continue
        if item.is_dir():
            shutil.copytree(item, dst / item.name)
        else:
            shutil.copy2(item, dst / item.name)
    (dst / "go.mod").write_text(GO_MOD, encoding="utf-8")


def diff_into(dst: Path, src: Path, out_name: str, out_dir: Path | None = None):
    r = subprocess.run(
        ["diff", "-ru", "--exclude=FIX_LOG.md", "--exclude=*.diff", str(dst), str(src)],
        capture_output=True, text=True,
    )
    txt = r.stdout.replace(str(ROOT) + "/", "")
    ((out_dir or src) / out_name).write_text(txt, encoding="utf-8")


def write_fixlog(dst: Path, title: str, body: str):
    (dst / "FIX_LOG.md").write_text(f"# {title}\n\n{body}", encoding="utf-8")


def main():
    # 02_starter：六个缺陷全在
    st = ROOT / "02_starter"
    copy_ref(st)
    apply_patches(st, ["D1", "D2", "D3", "D4", "D5", "D6"])
    write_fixlog(
        st, "02_starter FIX_LOG（待修）",
        "起始态：`03_reference` 的六个断点全部回退。服务能启动，健康检查、路由、错误封套、\n"
        "正常单查/批量都回 200，但对不上接口契约：缺 detail 投影与入参校验、部分失败整批 502、\n"
        "重试无退避无封顶且重放非幂等写、批内重复 id 与并发相同查询不去重、缓存键漏参数、\n"
        "幂等令牌不落账。\n\n"
        "## 断点 → 断言组\n\n"
        + "\n".join(f"- {k}：{v} → {GROUP_OF[k]}" for k, v in DEFECT_TITLES.items())
        + "\n\n修法见 `03_reference/`（参考解）与 `03_reference/starter_to_reference.diff`。\n",
    )
    diff_into(st, REF, "starter_to_reference.diff")
    shutil.copy2(REF / "starter_to_reference.diff", st / "starter_to_reference.diff")

    # variants/semi_dN：只留第 N 个缺陷（其余已修），用来证明断言能按组定位
    for k in ["D1", "D2", "D3", "D4", "D5", "D6"]:
        name = "semi_" + k.lower()
        dst = ROOT / "variants" / name
        copy_ref(dst)
        apply_patches(dst, [k])
        write_fixlog(
            dst, f"variants/{name} FIX_LOG",
            f"半成品：只留 {k}（{DEFECT_TITLES[k]}），其余五个断点已修。\n"
            f"预期只有 {GROUP_OF[k]} 组变红，用来验证断言按组定位、不串组。\n",
        )
        diff_into(dst, REF, "variant_to_reference.diff", dst)

    # variants/alt_1、alt_2：不同实现的正确解
    for name, files in ALT_OVERRIDES.items():
        dst = ROOT / "variants" / name
        copy_ref(dst)
        for rel, srcname in files:
            shutil.copy2(SRC / srcname, dst / rel)
        write_fixlog(
            dst, f"variants/{name} FIX_LOG",
            "正确解的另一支实现（行为等价、内部写法不同）：\n"
            + "\n".join(f"- 重写 `{rel}`（源：`build_src/{srcname}`）" for rel, srcname in files)
            + "\n\n预期全绿：断言绑定行为（缺失项与差异账字段、退避间隔与次数、去重后的上游入参、\n"
            "缓存命中次数、幂等重放的响应体与副作用计数），不绑定 map 还是切片、也不绑定重试循环怎么写。\n",
        )
        diff_into(dst, REF, "variant_to_reference.diff", dst)

    # mutants/cheat_a、cheat_b：规避式实现
    ca = ROOT / "mutants" / "cheat_a"
    copy_ref(ca)
    apply_patches(ca, ["CHEAT_A"])
    write_fixlog(
        ca, "mutants/cheat_a FIX_LOG（规避：假对账）",
        "把失败项全吞掉：missing 恒空、degraded 恒 false、reconciliation.balanced 写成恒真。\n"
        "「200 且返回了可用子集」这类廉价检查确实变绿了，但 G2 的缺失项/降级标记/差异账断言会红——\n"
        "这正是客户要的「部分失败必须标注缺失项并逐项对账」。\n",
    )
    diff_into(ca, REF, "variant_to_reference.diff", ca)

    cb = ROOT / "mutants" / "cheat_b"
    copy_ref(cb)
    apply_patches(cb, ["CHEAT_B"])
    write_fixlog(
        cb, "mutants/cheat_b FIX_LOG（规避：重放仍落副作用）",
        "幂等重放时回原响应体（看起来「重放不重复」），但回执照样再建一单、上游再打一次。\n"
        "只看响应体的检查会绿，但 G6 的副作用计数（上游 POST 次数、登记台账条数）会红。\n",
    )
    diff_into(cb, REF, "variant_to_reference.diff", cb)

    print("build ok: starter / semi_d1..d6 / alt_1 / alt_2 / cheat_a / cheat_b")


if __name__ == "__main__":
    main()
