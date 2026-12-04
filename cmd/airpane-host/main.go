//go:build windows

package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"airpane/internal/discovery"
	"airpane/internal/host"
	"airpane/internal/winapi"
)

func main() {
	winapi.EnablePerMonitorDPI()

	uiPanel := flag.String("ui-panel", "", "内部参数：仅打开临时控制面板子窗口")
	headless := flag.Bool("headless", false, "无界面命令行模式运行")
	tray := flag.Bool("tray", false, "启动后直接隐入系统托盘（开机自启使用，0 WebView2 进程）")
	port := flag.Int("port", 0, "覆盖监听端口 (默认 9477)")
	pin := flag.String("pin", "", "覆盖访问 PIN 码")
	configPath := flag.String("config", "", "自定义配置文件路径")
	flag.Parse()

	// Ephemeral UI panel child process mode: exits completely on window close -> 100% RAM reclaimed!
	if *uiPanel != "" {
		if err := host.RunUIPanelChild(*uiPanel); err != nil {
			log.Fatalf("面板窗口启动失败: %v", err)
		}
		return
	}

	cfgStore := host.LoadConfigStore(*configPath)

	// Enforce single-instance daemon when using default config (allows isolated test instances with custom --config)
	if *configPath == "" {
		guard, acquired, _ := winapi.AcquireSingleInstance("Local\\AirPaneHostSingleton")
		if !acquired {
			// Another AirPane Host daemon is already running! Grant foreground permission then pop open its panel.
			if !*tray && !*headless {
				winapi.AllowAnyForegroundWindow()
				p := cfgStore.Get().Port
				c := &http.Client{Timeout: 800 * time.Millisecond}
				resp, err := c.Post(fmt.Sprintf("http://127.0.0.1:%d/api/local/show-panel", p), "application/json", nil)
				if err == nil {
					_ = resp.Body.Close()
				}
			}
			return
		}
		defer guard.Release()
	}

	if *port > 0 || *pin != "" {
		_ = cfgStore.Update(func(c *host.Config) {
			if *port > 0 {
				c.Port = *port
			}
			if *pin != "" {
				c.PIN = *pin
			}
		})
	}

	srv := host.NewServer(cfgStore)

	if *headless {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		addr, err := srv.Start(ctx)
		if err != nil {
			log.Fatalf("启动被控端失败: %v", err)
		}
		cfg := cfgStore.Get()
		fmt.Printf("AirPane Host 已启动 (无界面轻量化模式 · %.1f MB)\n", winapi.CurrentWorkingSetMB())
		fmt.Printf("监听地址: %s (局域网 IP: %s:%d)\n", addr, discovery.GetBestLANIP(), cfg.Port)
		fmt.Printf("访问 PIN: %s\n", cfg.PIN)
		fmt.Printf("文件接收目录: %s\n", cfg.ReceiveDir)
		<-ctx.Done()
		srv.Stop()
		return
	}

	if err := host.RunDaemon(srv, *tray); err != nil {
		log.Fatalf("AirPane Host 启动失败: %v", err)
	}
}
