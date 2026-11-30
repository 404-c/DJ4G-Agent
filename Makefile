# DJ4G-Agent 常用命令
#
#   make agent      构建 linux/arm64 二进制到 dist/
#   make test       跑单元测试
#   make ipk        构建 ipk（VERSION=x 指定版本）
#   make push       构建并更新设备上已安装的二进制 + 重启 + 查状态（日常改代码用这个）
#   make deploy     全新/完整部署（调 scripts/deploy-dj4g.sh：二进制+助手+init）
#   make release    打 tag 并推送，由 GitHub Actions 自动构建并发布 Release
#   make doctor     检查本机工具链
#   make clean      清理 dist/
#
# 设备参数：ROUTER=root@192.168.31.1 [ROUTER_PASS=密码]
# 包版本：默认 0.1.1-r2（当前已发布）；发新版用 make VERSION=0.1.2-r1 ipk/release

SHELL := /bin/sh

VERSION ?= 0.1.1-r2
ARCH ?= arm64
BIN := dist/DJ4G-Agent
ROUTER ?=
ROUTER_PASS ?=

SSH := ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=15
SCP := scp -O -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null

.PHONY: help agent test ipk push deploy release doctor clean

help:
	@sed -n '3,10p' Makefile | sed 's/^#   //'

agent:
	@mkdir -p dist
	GOOS=linux GOARCH=$(ARCH) CGO_ENABLED=0 \
		go build -mod=vendor -trimpath -buildvcs=false \
		-ldflags "-s -w -X airsim.local/dj4g/internal/gatewayd.version=$(VERSION)" \
		-o $(BIN) ./cmd/airsim-integrated
	@echo "== $(BIN) $$(du -h $(BIN) | cut -f1)"

test:
	go test ./cmd/airsim-integrated ./internal/audio ./internal/gateway ./internal/gatewayd

ipk:
	VERSION=$(VERSION) GOARCH=$(ARCH) packaging/ipk/build-ipk.sh

push: agent
	@test -n "$(ROUTER)" || { echo "用法: make push ROUTER=root@192.168.31.1 [ROUTER_PASS=...]"; exit 1; }
	@set -e; \
	SSH="$(SSH)"; SCP="$(SCP)"; \
	if [ -n "$(ROUTER_PASS)" ]; then \
		export SSHPASS='$(ROUTER_PASS)'; \
		SSH="sshpass -e $$SSH"; \
		SCP="sshpass -e $$SCP"; \
	fi; \
	$$SCP $(BIN) $(ROUTER):/tmp/DJ4G-Agent.new; \
	$$SSH $(ROUTER) '\
		if [ -x /usr/bin/DJ4G-Agent ]; then D=/usr/bin/DJ4G-Agent; else D=/root/DJ4G-Agent; fi; \
		cp -f $$D $$D.bak 2>/dev/null || true; \
		cp -f /tmp/DJ4G-Agent.new $$D; chmod 755 $$D; \
		/etc/init.d/DJ4G-Agent restart; sleep 10; \
		echo "installed: $$D"; \
		curl -s -m 3 -o /dev/null -w "status=%{http_code}\n" http://127.0.0.1:7581/status'

deploy:
	@test -n "$(ROUTER)" || { echo "用法: make deploy ROUTER=root@192.168.31.1 ROUTER_PASS=... GEN_CERT_CN=<域名/IP>"; exit 1; }
	ROUTER="$(ROUTER)" ROUTER_PASS="$(ROUTER_PASS)" GEN_CERT_CN="$(GEN_CERT_CN)" \
		TLS_CERT="$(TLS_CERT)" TLS_KEY="$(TLS_KEY)" ARCH="$(ARCH)" \
		SERIAL="$(SERIAL)" INTERFACE="$(INTERFACE)" \
		RELAY_TLS_CERT="$(RELAY_TLS_CERT)" RELAY_TLS_KEY="$(RELAY_TLS_KEY)" \
		RELAY_PUBLIC_URL="$(RELAY_PUBLIC_URL)" RELAY_OUR_HOSTS="$(RELAY_OUR_HOSTS)" \
		scripts/deploy-dj4g.sh

release:
	@test -z "$$(git status --porcelain)" || { echo "工作区不干净，先提交"; exit 1; }
	git tag "v$(VERSION)"
	git push origin "v$(VERSION)"
	@echo "已推送 tag v$(VERSION)，CI 会自动构建并发版："
	@echo "https://github.com/404-c/DJ4G-Agent/actions"

doctor:
	@echo "go:      $$(go version 2>/dev/null || echo '缺失')"
	@echo "ssh:     $$(command -v ssh || echo '缺失')"
	@echo "sshpass: $$(command -v sshpass || echo '缺失（用密钥登录可不需要）')"
	@echo "openssl: $$(command -v openssl || echo '缺失（自签证书需要）')"
	@echo "gh:      $$(command -v gh || echo '缺失（发版需要）')"

clean:
	rm -rf dist
