package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/ButterFuture/GoQuark/internal/config"
	"github.com/ButterFuture/GoQuark/internal/launcher"
	"github.com/ButterFuture/GoQuark/internal/output"
)

// cmdApp manages the optional macOS GoQuark.app launcher:
//
//	goquark app install | remove | status [--dir DIR] [--config PATH] [--json]
//
// `goquark app decline` (not in usage) only records "no" for the launcher
// question; install.sh calls it so the TUI does not ask again.
func cmdApp(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: goquark app <install|remove|status> [--dir DIR] [--json]")
		os.Exit(1)
	}
	sub := args[0]
	fs := flag.NewFlagSet("app "+sub, flag.ExitOnError)
	dir := fs.String("dir", launcher.DefaultDir(), "where GoQuark.app goes (default ~/Applications, or GOQUARK_APP_DIR)")
	cfgPath := fs.String("config", "", "config path")
	jsonOut := fs.Bool("json", false, "JSON output")
	_ = fs.Parse(args[1:])
	wantJSON := *jsonOut || output.IsAgentLike() || os.Getenv("GOQUARK_OUTPUT") == "json"

	if sub != "status" && sub != "decline" && !launcher.Supported() {
		fatal(launcher.ErrUnsupported)
	}
	switch sub {
	case "install":
		app, err := launcher.InstallSelf(*dir)
		if err != nil {
			fatal(err)
		}
		recordLauncherPrompt(*cfgPath, launcher.PromptAdded)
		st := launcher.Inspect(*dir)
		if wantJSON {
			printJSON(st)
			return
		}
		fmt.Printf("已添加 %s\n启动: %s tui\n从访达的「应用程序」、启动台或程序坞打开即可。\n", app, st.Target)
	case "remove":
		app, err := launcher.Remove(*dir)
		if err != nil {
			fatal(err)
		}
		recordLauncherPrompt(*cfgPath, launcher.PromptDeclined)
		if wantJSON {
			printJSON(map[string]any{"path": app, "removed": true})
			return
		}
		fmt.Printf("已移除 %s\n", app)
	case "status":
		st := launcher.Inspect(*dir)
		if wantJSON {
			printJSON(map[string]any{"supported": launcher.Supported(), "launcher": st})
			return
		}
		switch {
		case !launcher.Supported():
			fmt.Println("GoQuark.app 启动器只支持 macOS。")
		case !st.Exists:
			fmt.Printf("未添加（%s）。运行 goquark app install 添加。\n", st.Path)
		case !st.Ours:
			fmt.Printf("%s 已存在，但不是 GoQuark 生成的。\n", st.Path)
		case st.Missing:
			fmt.Printf("已添加：%s\n但它启动的 %s 已不存在，运行 goquark app install 重新生成。\n", st.Path, st.Target)
		case st.Outdated:
			fmt.Printf("已添加：%s\n它是旧版启动器，运行 goquark app install 重新生成。\n", st.Path)
		default:
			fmt.Printf("已添加：%s\n启动: %s tui\n", st.Path, st.Target)
		}
	case "decline":
		recordLauncherPrompt(*cfgPath, launcher.PromptDeclined)
	default:
		fmt.Fprintf(os.Stderr, "unknown app command %q (install, remove, status)\n", sub)
		os.Exit(1)
	}
}

// recordLauncherPrompt saves the launcher answer so nobody asks again. A
// config that cannot be saved only means the TUI may ask once more.
func recordLauncherPrompt(cfgPath, answer string) {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return
	}
	if cfg.LauncherPrompt == answer {
		return
	}
	cfg.LauncherPrompt = answer
	_ = cfg.Save()
}

func printJSON(v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Println(string(b))
}
