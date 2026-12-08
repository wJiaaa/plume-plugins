# Plume v2 插件市场统一工程入口（显式 GOWORK=off，零第三方构建工具依赖）

SHELL := /usr/bin/env bash
export GOWORK := off

MARKET_PUBLISHED_URL ?= https://wjiaaa.github.io/plume-plugins/registry-v2.json

.PHONY: help fmt fmt-check validate test race check build build-all dist dist-check install sync-skills clean

help: ## 显示全部可用命令
	@grep -E '^[a-zA-Z0-9_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-14s\033[0m %s\n", $$1, $$2}'

fmt: ## 使用 gofmt 格式化 pkg、tools/market 与全部 Go 插件源码
	gofmt -s -w pkg tools/market plugins

fmt-check: ## 检查 Go 源码是否已通过 gofmt 格式化
	@u="$$(gofmt -s -l pkg tools/market plugins)"; \
	if [ -n "$$u" ]; then echo "FAIL: 以下文件未通过 gofmt 检查（请执行 make fmt）：" >&2; echo "$$u" >&2; exit 1; fi; \
	echo "OK  gofmt 通过"

validate: ## 校验 catalog.json、pkg、全部 v2 插件清单/无本地 replace、技能合集、连接器与 PNG 图标
	(cd tools/market && go run . validate --root "$(CURDIR)")

test: ## 并发运行 pkg、tools/market 与全部 Go 插件的 go vet 与单元测试
	(cd tools/market && go run . test --root "$(CURDIR)")

race: ## 并发运行 pkg、tools/market 与全部 Go 插件的 go vet 与 -race 竞态测试
	(cd tools/market && go run . test --root "$(CURDIR)" --race)

check: fmt-check validate race ## 本地提交前全量门禁（格式 + 市场校验 + 全模块 -race 测试）

build: ## 构建全部 Go 原生插件的当前平台二进制并回写 manifest.json
	(cd tools/market && go run . build --root "$(CURDIR)")

build-all: ## 为 6 大平台交叉构建全部 Go 原生插件并回写 manifest.json
	(cd tools/market && go run . build --root "$(CURDIR)" --all)

dist: ## 在临时目录 6 平台交叉构建并打包 dist/registry-v2.json（不污染工作区；传 PLUME_SIGN_KEY 自动签发）
	(cd tools/market && go run . dist --root "$(CURDIR)" --out "$(CURDIR)/dist")

dist-check: ## 打包 dist/ 并对照线上 registry-v2.json 校验已发版本内容不可变
	(cd tools/market && go run . dist --root "$(CURDIR)" --out "$(CURDIR)/dist" --published "$(MARKET_PUBLISHED_URL)")

install: ## 临时构建当前平台产物并原子安装全部插件至本地 <DataDir>/local-plugins（不脏工作区）
	(cd tools/market && go run . install --root "$(CURDIR)")

sync-skills: ## 从上游同步技能合集（可传 SKILLS="ui-ux-pro-max" 指定单个）
	node scripts/sync-skills.mjs $(SKILLS)

clean: ## 清理本地构建产物与 dist/
	rm -rf dist plugins/*/bin plugins/*/dist plugins/*/manifest.sig plugins/*/release
