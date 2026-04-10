package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"text/tabwriter"
	"time"
)

const version = "1.0.0"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}
	switch os.Args[1] {
	case "start":
		cmdStart(os.Args[2:])
	case "keys":
		cmdKeys(os.Args[2:])
	case "logs":
		cmdLogs(os.Args[2:])
	case "version":
		fmt.Printf("miniroute v%s\n", version)
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n", os.Args[1])
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println(`OmniRoute — OpenAI/Anthropic 双端点 API 代理

Usage:
  miniroute <command> [options]

Commands:
  start    启动代理服务
  keys     查看 Key 池状态
  logs     查看审计日志
  version  查看版本

使用 "miniroute <command> -h" 查看子命令帮助。`)
}

// --- start ---

func cmdStart(args []string) {
	fs := flag.NewFlagSet("start", flag.ExitOnError)
	addr := fs.String("addr", "", "监听地址 (默认: 0.0.0.0:9090)")
	configPath := fs.String("config", "config.json", "配置文件路径")
	stickyLimit := fs.Int("sticky", 0, "同一 Key 连续使用次数上限")
	auditDir := fs.String("audit", "", "审计日志目录")
	fs.Parse(args)

	cfg, err := LoadConfig(*configPath)
	if err != nil {
		log.Fatalf("加载配置失败: %v", err)
	}
	if *addr != "" {
		cfg.ListenAddr = *addr
	}
	if *stickyLimit > 0 {
		cfg.StickyLimit = *stickyLimit
	}
	if *auditDir != "" {
		cfg.AuditLogPath = *auditDir
	}
	if cfg.AuditLogPath == "" {
		cfg.AuditLogPath = "audit_logs"
	}
	// 检查至少配置了一个上游地址
	if cfg.OpenAIBaseURL == "" && cfg.AnthropicBaseURL == "" {
		log.Fatalf("配置文件中至少需要设置 openai_base_url 或 anthropic_base_url 其中一个")
	}
	if len(cfg.APIKeys) == 0 {
		log.Fatalf("配置文件中未设置 api_keys，请编辑 config.json")
	}

	pool := NewKeyPool(cfg.APIKeys, cfg.StickyLimit)
	audit, err := NewAuditLogger(cfg.AuditLogPath)
	if err != nil {
		log.Fatalf("初始化审计日志失败: %v", err)
	}
	defer audit.Close()

	audit.Log(AuditEntry{
		Action: "server.start",
		Details: map[string]interface{}{
			"addr":         cfg.ListenAddr,
			"key_count":    len(cfg.APIKeys),
			"sticky_limit": cfg.StickyLimit,
			"auth_enabled": cfg.ProxyAPIKey != "",
		},
	})

	handler := NewProxyHandler(pool, audit, cfg)
	authMode := "开放模式"
	if cfg.ProxyAPIKey != "" {
		authMode = "鉴权模式"
	}

	fmt.Printf("╔══════════════════════════════════════════════╗\n")
	fmt.Printf("║  OmniRoute v%s                            ║\n", version)
	fmt.Printf("║  OpenAI/Anthropic 双端点 API 代理           ║\n")
	fmt.Printf("╠══════════════════════════════════════════════╣\n")
	fmt.Printf("║  Listen:  %-33s ║\n", cfg.ListenAddr)
	fmt.Printf("║  Keys:    %-33d ║\n", len(cfg.APIKeys))
	fmt.Printf("║  Sticky:  %-33d ║\n", cfg.StickyLimit)
	fmt.Printf("║  Auth:    %-33s ║\n", authMode)
	fmt.Printf("║  Audit:   %-33s ║\n", cfg.AuditLogPath)
	fmt.Printf("╠══════════════════════════════════════════════╣\n")
	fmt.Printf("║  /v1/*          -> OpenAI 格式              ║\n")
	fmt.Printf("║  /anthropic/*   -> Anthropic 格式            ║\n")
	fmt.Printf("║  /health        -> 健康检查                  ║\n")
	fmt.Printf("║  /stats         -> Key 池统计                ║\n")
	fmt.Printf("╚══════════════════════════════════════════════╝\n")
	fmt.Println()
	fmt.Println(pool.String())

	server := &http.Server{
		Addr:         cfg.ListenAddr,
		Handler:      handler,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 600 * time.Second,
		IdleTimeout:  120 * time.Second,
	}
	log.Printf("服务启动于 %s  %s", cfg.ListenAddr, authMode)
	if err := server.ListenAndServe(); err != nil {
		audit.Log(AuditEntry{Action: "server.stop", Error: err.Error()})
		log.Fatalf("服务错误: %v", err)
	}
}

// --- keys ---

func cmdKeys(args []string) {
	fs := flag.NewFlagSet("keys", flag.ExitOnError)
	configPath := fs.String("config", "config.json", "配置文件路径")
	fs.Parse(args)

	cfg, err := LoadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "错误: %v\n", err)
		os.Exit(1)
	}
	if len(cfg.APIKeys) == 0 {
		fmt.Fprintln(os.Stderr, "配置文件中未设置 api_keys")
		os.Exit(1)
	}

	pool := NewKeyPool(cfg.APIKeys, cfg.StickyLimit)
	stats := pool.Stats()
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "INDEX\tMASKED KEY\tACTIVE\tTOTAL\tFAILED\tCONSECUTIVE\tBACKOFF")
	fmt.Fprintln(tw, "─────\t──────────\t──────\t─────\t──────\t──────────\t───────")
	for _, s := range stats {
		fmt.Fprintf(tw, "%d\t%s\t%v\t%d\t%d\t%d\t%d\n",
			s.Index, s.MaskedKey, s.IsActive,
			s.TotalRequests, s.FailedRequests,
			s.ConsecutiveUseCount, s.BackoffLevel)
	}
	tw.Flush()
}

// --- logs ---

func cmdLogs(args []string) {
	fs := flag.NewFlagSet("logs", flag.ExitOnError)
	auditDir := fs.String("dir", "audit_logs", "审计日志目录")
	action := fs.String("action", "", "按 action 过滤")
	status := fs.String("status", "", "按 status 过滤")
	sessions := fs.Bool("sessions", false, "按会话查看（合并多轮对话）")
	sessionID := fs.String("session", "", "查看指定会话完整内容")
	limit := fs.Int("limit", 20, "最大显示条数")
	offset := fs.Int("offset", 0, "分页偏移")
	fs.Parse(args)

	audit, err := NewAuditLogger(*auditDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "错误: %v\n", err)
		os.Exit(1)
	}
	defer audit.Close()

	// View specific session
	if *sessionID != "" {
		printSession(audit, *sessionID)
		return
	}

	// List sessions
	if *sessions {
		listSessions(audit)
		return
	}

	// Default: per-request summary
	entries, err := audit.Query(AuditFilter{
		Action: *action,
		Status: *status,
		Limit:  *limit,
		Offset: *offset,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "错误: %v\n", err)
		os.Exit(1)
	}
	if len(entries) == 0 {
		fmt.Println("未找到审计日志。")
		return
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "时间\tSESSION\tACTION\tKEY\tIP\t状态\t耗时\tTOKEN(入/出)")
	fmt.Fprintln(tw, "────────────────────\t───────\t──────\t───\t─────────\t────\t────\t───────────")
	for _, e := range entries {
		ts := e.Timestamp
		if len(ts) > 19 {
			ts = ts[:19]
		}
		sid := "-"
		if e.SessionID != "" {
			sid = e.SessionID[:8]
		}
		ip := "-"
		if e.ClientIP != "" {
			ip = e.ClientIP
		}
		tokens := "-"
		if e.PromptTokens > 0 || e.CompletionTokens > 0 {
			prefix := ""
			if e.TokensEstimated {
				prefix = "~"
			}
			tokens = fmt.Sprintf("%s%d/%d", prefix, e.PromptTokens, e.CompletionTokens)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			ts, sid, e.Action, e.KeyUsed, ip, e.Status, e.Duration, tokens)
	}
	tw.Flush()
	fmt.Printf("\n共 %d 条 (offset=%d)\n", len(entries), *offset)
}

func listSessions(audit *AuditLogger) {
	sessions, err := audit.ListSessions()
	if err != nil {
		fmt.Fprintf(os.Stderr, "错误: %v\n", err)
		os.Exit(1)
	}
	if len(sessions) == 0 {
		fmt.Println("无会话记录。")
		return
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SESSION\t轮次\tTOKEN(入/出/总)\t模型\t格式\tIP\t最后更新")
	fmt.Fprintln(tw, "───────\t────\t──────────────\t────\t────\t──\t────────")
	for _, s := range sessions {
		sid := s.SessionID
		if len(sid) > 8 {
			sid = sid[:8]
		}
		ts := s.UpdatedAt
		if len(ts) > 19 {
			ts = ts[:19]
		}
		fmt.Fprintf(tw, "%s\t%d\t%d/%d/%d\t%s\t%s\t%s\t%s\n",
			sid, s.TotalTurns, s.PromptTokens, s.CompletionTokens, s.TotalTokens,
			s.Model, s.Format, s.ClientIP, ts)
	}
	tw.Flush()
	fmt.Printf("\n共 %d 个会话\n", len(sessions))
}

func printSession(audit *AuditLogger, sid string) {
	s, err := audit.GetSession(sid)
	if err != nil {
		fmt.Fprintf(os.Stderr, "未找到会话 %s: %v\n", sid, err)
		os.Exit(1)
	}

	fmt.Printf("━━━ 会话 %s ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━\n", s.SessionID)
	fmt.Printf("  客户端:   %s\n", s.ClientIP)
	fmt.Printf("  模型:     %s (%s)\n", s.Model, s.Format)
	fmt.Printf("  创建:     %s\n", s.CreatedAt[:19])
	fmt.Printf("  最后活动: %s\n", s.UpdatedAt[:19])
	fmt.Printf("  总轮次:   %d\n", s.TotalTurns)
	fmt.Printf("  总 Token: prompt=%d  completion=%d  total=%d\n", s.PromptTokens, s.CompletionTokens, s.TotalTokens)
	fmt.Println()

	for i, t := range s.Turns {
		fmt.Printf("  ── Turn %d (#%d) ───────────────────────────────\n", i+1, t.ID)
		fmt.Printf("  时间:  %s\n", t.Timestamp[:19])
		fmt.Printf("  Key:   %s (index=%d)\n", t.KeyUsed, t.KeyIndex)
		fmt.Printf("  状态:  %s  耗时: %s\n", t.Status, t.Duration)
		fmt.Printf("  Token: prompt=%d  completion=%d  total=%d\n", t.PromptTokens, t.CompletionTokens, t.TotalTokens)
		if t.Error != "" {
			fmt.Printf("  错误:  %s\n", t.Error)
		}

		// Request messages
		if reqMap, ok := t.Request.(map[string]interface{}); ok {
			if msgs, ok := reqMap["messages"].([]interface{}); ok {
				for _, m := range msgs {
					if msg, ok := m.(map[string]interface{}); ok {
						role, _ := msg["role"].(string)
						content, _ := msg["content"].(string)
						if content != "" {
							if len(content) > 200 {
								content = content[:200] + "..."
							}
							fmt.Printf("  [%s]: %s\n", role, content)
						}
						if tcs, ok := msg["tool_calls"].([]interface{}); ok {
							for _, tc := range tcs {
								if fn, ok := tc.(map[string]interface{}); ok {
									if f, ok := fn["function"].(map[string]interface{}); ok {
										fmt.Printf("  [tool_call]: %s(%s)\n", f["name"], f["arguments"])
									}
								}
							}
						}
					}
				}
			}
			if tools, ok := reqMap["tools"].([]interface{}); ok {
				names := []string{}
				for _, tool := range tools {
					if t, ok := tool.(map[string]interface{}); ok {
						if fn, ok := t["function"].(map[string]interface{}); ok {
							if name, _ := fn["name"].(string); name != "" {
								names = append(names, name)
							}
						}
					}
				}
				if len(names) > 0 {
					fmt.Printf("  [tools]: %s\n", strings.Join(names, ", "))
				}
			}
		}

		// Response content
		if respMap, ok := t.Response.(map[string]interface{}); ok {
			if choices, ok := respMap["choices"].([]interface{}); ok && len(choices) > 0 {
				if c, ok := choices[0].(map[string]interface{}); ok {
					if msg, ok := c["message"].(map[string]interface{}); ok {
						if content, _ := msg["content"].(string); content != "" {
							clean := strings.TrimSpace(content)
							if len(clean) > 200 {
								clean = clean[:200] + "..."
							}
							if clean != "" {
								fmt.Printf("  [assistant]: %s\n", clean)
							}
						}
					}
				}
			}
		}
		fmt.Println()
	}
}
