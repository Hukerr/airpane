//go:build windows

package main

import (
	"flag"
	"log"

	"airpane/internal/client"
	"airpane/internal/winapi"
)

func main() {
	winapi.EnablePerMonitorDPI()

	hostAddr := flag.String("host", "", "被控端地址，如 192.168.1.100:9477")
	pin := flag.String("pin", "", "被控端访问 PIN 码")
	displayID := flag.Int("display", 1, "初始连接的显示器编号 (1..N)")
	popout := flag.Bool("popout", false, "以独立副屏窗口模式启动")
	muted := flag.Bool("muted", false, "初始静音启动（独立副屏默认静音）")
	flag.Parse()

	opts := client.LaunchOptions{
		HostAddr:  *hostAddr,
		PIN:       *pin,
		DisplayID: *displayID,
		Popout:    *popout,
		Muted:     *muted,
		AutoConn:  *hostAddr != "" && *pin != "",
	}

	if err := client.Run(opts); err != nil {
		log.Fatalf("AirPane Client 启动失败: %v", err)
	}
}
