# Dockerfile · 交付包复跑镜像（kit_20723 · Go 微服务 · 轨迹查询服务接口联调）
# 用法：包根落 Dockerfile（与 README.md 同级）。CMD 入口为包内 verifier 真实路径。
FROM golang:1.22-bookworm

ENV GOCACHE=/tmp/go-build \
    GOFLAGS=-mod=mod \
    GOPROXY=off \
    REPORT_DIR=/srv/out

WORKDIR /srv

# verifier 由 python3 驱动（run_verifier.py 包装 go test ./suite）；Go 标准库测试，无第三方依赖
RUN apt-get update \
    && apt-get install -y --no-install-recommends python3 ca-certificates \
    && rm -rf /var/lib/apt/lists/*

# 拷判分包（.dockerignore 负责排除 .git / __pycache__ / 归档）
COPY . .

# 判分产物一律写 /srv/out（/srv 本体对 runner 只读，写 /srv 会 Permission denied）
RUN mkdir -p /srv/out && chmod 777 /srv/out \
    && chmod -R a+rX /srv \
    && (useradd -m -u 10001 runner || true)

USER 10001

# 复跑入口：对参考解跑 verifier（68/68 全绿，exit 0）
CMD ["python3", "04_verifier/run_verifier.py", "03_reference", "--json", "/srv/out/verify_reference.json"]

# 验证（提交前实跑过再写进 RUN_LOG）：
#   docker build -t kit-20723-verify . && docker run --rm kit-20723-verify
#   docker run --rm -v $PWD/out:/srv/out kit-20723-verify   # 取回判分报告
