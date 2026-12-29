# variants/alt_2 FIX_LOG

正确解的另一支实现（行为等价、内部写法不同）：
- 重写 `internal/trace/idem.go`（源：`build_src/alt_2/idem.go`）
- 重写 `internal/trace/upstream.go`（源：`build_src/alt_2/upstream.go`）

预期全绿：断言绑定行为（缺失项与差异账字段、退避间隔与次数、去重后的上游入参、
缓存命中次数、幂等重放的响应体与副作用计数），不绑定 map 还是切片、也不绑定重试循环怎么写。
