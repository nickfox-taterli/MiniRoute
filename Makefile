BINARY  := miniroute
VERSION := 1.0.0

GO      := go
LDFLAGS := -s -w -X main.version=$(VERSION)

PREFIX      ?= /usr/local
ETCDIR      ?= /etc/miniroute
SYSTEMDDIR ?= /etc/systemd/system
LOGDIR      ?= /var/log/miniroute

.PHONY: build clean run install uninstall

build:
	CGO_ENABLED=0 GOOS=$$(go env GOOS) GOARCH=$$(go env GOARCH) \
	$(GO) build -ldflags "$(LDFLAGS)" -o $(BINARY) .

clean:
	rm -f $(BINARY)
	rm -rf audit_logs

run: build
	./$(BINARY) start

install: build
	@echo "=== 安装 $(BINARY) v$(VERSION) ==="
	# 安装二进制
	install -d $(DESTDIR)$(PREFIX)/bin
	install -m 0755 $(BINARY) $(DESTDIR)$(PREFIX)/bin/$(BINARY)
	# 创建配置目录，复制示例配置（不覆盖已有配置）
	install -d $(DESTDIR)$(ETCDIR)
	@if [ ! -f $(DESTDIR)$(ETCDIR)/config.json ]; then \
		install -m 0600 config.example.json $(DESTDIR)$(ETCDIR)/config.json; \
		echo "已创建配置文件: $(ETCDIR)/config.json"; \
	else \
		echo "配置文件已存在，跳过: $(ETCDIR)/config.json"; \
	fi
	# 创建日志目录
	install -d $(DESTDIR)$(LOGDIR)
	# 安装 systemd 服务（根据实际路径替换 ExecStart）
	@sed 's|/usr/local/bin/miniroute|$(PREFIX)/bin/$(BINARY)|g; s|/etc/miniroute/config.json|$(ETCDIR)/config.json|g; s|/var/log/miniroute|$(LOGDIR)|g' \
		miniroute.service > /tmp/miniroute.service.tmp
	install -m 0644 /tmp/miniroute.service.tmp $(DESTDIR)$(SYSTEMDDIR)/miniroute.service
	rm -f /tmp/miniroute.service.tmp
	@echo "=== 安装完成 ==="
	@echo "  二进制:   $(PREFIX)/bin/$(BINARY)"
	@echo "  配置:     $(ETCDIR)/config.json"
	@echo "  日志:     $(LOGDIR)"
	@echo "  systemd:  $(SYSTEMDDIR)/miniroute.service"
	@echo ""
	@echo "请编辑 $(ETCDIR)/config.json 填入真实 Key，然后:"
	@echo "  systemctl daemon-reload"
	@echo "  systemctl enable --now miniroute"

uninstall:
	rm -f $(DESTDIR)$(PREFIX)/bin/$(BINARY)
	rm -f $(DESTDIR)$(SYSTEMDDIR)/miniroute.service
	@echo "已卸载二进制和 systemd 服务"
	@echo "配置和日志目录未删除，如需清理请手动执行:"
	@echo "  rm -rf $(ETCDIR) $(LOGDIR)"
