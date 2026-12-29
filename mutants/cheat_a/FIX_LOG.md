# mutants/cheat_a FIX_LOG（规避：假对账）

把失败项全吞掉：missing 恒空、degraded 恒 false、reconciliation.balanced 写成恒真。
「200 且返回了可用子集」这类廉价检查确实变绿了，但 G2 的缺失项/降级标记/差异账断言会红——
这正是客户要的「部分失败必须标注缺失项并逐项对账」。
