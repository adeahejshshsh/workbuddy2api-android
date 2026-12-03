// Package localtime 把进程的 time.Local 调到**真实本地时区**。
//
// 为什么需要：Android / Termux 上的 Go 二进制默认拿不到时区库 —— 系统没有
// /etc/localtime，$GOROOT/lib/time/zoneinfo.zip 在运行时也不保证存在，
// 于是 time.Local 退化成 UTC。表现就是 server.log 每行时间比当地时间慢 8 小时
// （08:55 而不是 16:55），面板「运行日志」跟着一起错，排障时对时间戳全靠猜。
//
// 三层保障：
//  1. import _ "time/tzdata" 把时区库**编进二进制**（约 +450KB），
//     LoadLocation 在任何环境都成立，不再依赖文件系统；
//  2. 时区名取自 TZ 环境变量（壳侧启动网关时注入系统时区 ID），
//     再退回 Android 的 persist.sys.timezone 属性；
//  3. 都拿不到就明确返回 UTC 并说明原因，不假装成功。
package localtime

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	// 时区库内嵌：Android/Termux 普遍缺 zoneinfo，没有这行 LoadLocation 必失败。
	_ "time/tzdata"
)

// init 在**包初始化阶段**就把时区定下来。
//
// 为什么不能只靠 main 里调一次：`internal/auth` 有个包级变量
// `var wbAtRestSecretKey = resolveAtRestSecretKey()`，它会在变量初始化阶段打一条
// 「使用内置 at-rest 密钥」的 WARN —— 那是进程最早的一行日志，早于 main()。
// 只改 main 的话，这行仍会是 UTC（实测：整份 server.log 只剩第一行差 8 小时）。
// Go 保证被导入包的 init 先于导入者的变量初始化，所以任何导入了本包的进程，
// 从第一行日志起就是本地时区。
func init() { note = Apply() }

// ApplyOnce 返回包初始化时算出的时区结论（幂等），供启动日志打印。
func ApplyOnce() string { return note }

var note = "UTC（尚未初始化）"

// Apply 解析时区并设置 time.Local，返回人类可读的结论（写进启动日志）。
//
// 只在进程启动最早期调用一次：之后所有 log.Printf 与 time.Now() 的格式化
// （reqlog 的 HH:MM:SS、面板运行日志）都跟着走。
func Apply() string {
	name := strings.TrimSpace(os.Getenv("TZ"))
	src := "TZ"
	if name == "" {
		name = androidTimeZone()
		src = "persist.sys.timezone"
	}
	if name == "" {
		return "UTC（未取到系统时区：TZ 为空且无 persist.sys.timezone）"
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return fmt.Sprintf("UTC（时区 %q 无法解析：%v）", name, err)
	}
	time.Local = loc
	now := time.Now()
	_, offset := now.Zone()
	return fmt.Sprintf("%s（来源 %s，UTC%+d，当前 %s）",
		name, src, offset/3600, now.Format("2006-01-02 15:04:05 MST"))
}

// androidTimeZone 读 Android 的系统时区属性（Termux 与 app 进程都能执行 getprop）。
func androidTimeZone() string {
	for _, bin := range []string{"/system/bin/getprop", "getprop"} {
		out, err := exec.Command(bin, "persist.sys.timezone").Output()
		if err != nil {
			continue
		}
		if v := strings.TrimSpace(string(out)); v != "" {
			return v
		}
		return ""
	}
	return ""
}
