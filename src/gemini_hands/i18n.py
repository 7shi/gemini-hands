from __future__ import annotations

import json
import os

LANGUAGES = ("zh", "en")
DEFAULT_LANGUAGE = "en"

_language = DEFAULT_LANGUAGE

ZH: dict[str, str] = {
    "cli.help": """Gemini Hands — 本地工作区 MCP 服务（单进程绑定单个工作区目录）。

支持 Gemini 桌面端 stdio 模式（推荐本机使用），也支持本地/远程 HTTP 模式。
默认行为：自动注入工作区路径、AGENTS.md / CLAUDE.md、.agents/skills 索引；macOS 自动开启 Seatbelt 沙箱，Linux 自动探测并开启 bwrap 沙箱（独立可写虚拟 $HOME + 虚拟 /tmp，遮蔽私钥与个人目录；嵌套受限或不可用时自动降级为命令确认拦截）。

常用命令:
  gemini-hands stdio --workspace <目录>    启动 stdio MCP 服务（适合 Gemini 桌面端 / CLI 客户端）
  gemini-hands serve [参数]                按 ~/.gemini-hands/config.json 启动 HTTP 服务（或加 --stdio）
  gemini-hands setup                       打开交互式配置界面
  gemini-hands init --connect <模式>       用命令行写入配置文件（local / tailscale / cloudflare / public）
  gemini-hands config [show|path|set]      查看或修改配置，例如: config set workspace=~/项目 language=zh
  gemini-hands url                         显示当前 HTTP MCP 地址
  gemini-hands password                    显示授权主人密码
  gemini-hands stop                        停止正在运行的 HTTP 服务
  gemini-hands doctor                      检查配置与隧道状态
  gemini-hands version                     显示版本
  gemini-hands help <子命令>               查看子命令详细参数（如 help stdio / help serve）

提供的 13 个 MCP 工具:
  文件/目录: read_file, write_file, edit_file, list_dir, grep_search, find_by_name
  命令/后台: run_command, manage_task (list/status/send_input/kill)
  代码编排:  execute, poll_execution, cancel_execution（隔离 Python 子集调用 tools.*）
  元信息:    list_skills, server_info

环境变量:
  GEMINI_HANDS_HOME            配置与默认审计日志目录（默认 ~/.gemini-hands）
  GEMINI_HANDS_AUDIT_LOG       审计日志路径，设为 off/none 可关闭（默认 ~/.gemini-hands/audit.jsonl）
  GEMINI_HANDS_NO_SANDBOX=1    禁用 OS 沙箱（macOS Seatbelt / Linux bwrap），退回命令确认拦截
  GEMINI_HANDS_SANDBOX_RO      额外只读放行的宿主机路径列表（等同 --sandbox-ro，按路径分隔符拼接）
  GEMINI_HANDS_NO_LOGIN_PATH=1 禁用 Unix 登录 shell PATH 自动继承
  GEMINI_HANDS_LANG            CLI 提示语言（zh / en）

MCP 客户端配置示例 (stdio):
  {
    "mcpServers": {
      "gemini-hands": {
        "command": "gemini-hands",
        "args": ["stdio", "--workspace", "/abs/path/to/project"]
      }
    }
  }
""",
    "cli.init": "用命令行一次性写入配置",
    "cli.setup": "打开配置界面并直接进入修改",
    "cli.doctor": "检查当前接法",
    "cli.status": "同 doctor",
    "cli.password": "显示主人密码",
    "cli.url": "显示网页版 Gemini 要填的 MCP 地址",
    "cli.stop": "停掉正在跑的 HTTP 服务",
    "cli.config": "查看或修改当前配置",
    "cli.config_show": "打印当前配置",
    "cli.config_path": "打印配置文件路径",
    "cli.config_set": "改一项或几项，不必重写全部",
    "cli.config_pairs": "key=value，如 workspace=~/项目 language=en",
    "cli.workspace_help": "run_command 的起始目录，默认家目录",
    "cli.serve": "按配置启动 HTTP",
    "cli.serve_stdio": "改用 stdin/stdout，不监听端口",
    "cli.serve_setup": "启动前先打开配置界面",
    "cli.stdio": "用 stdin/stdout 提供同一套工具",
    "cli.written": "已写入 {path}",
    "cli.config_file": "配置文件: {path}",
    "cli.password_label": "主人密码: {token}",
    "cli.password_reused": "（沿用 ~/.gemini-hands/auth.json，可用 gemini-hands password 再看）",
    "cli.password_new": "新生成的主人密码:",
    "cli.password_copied": "已复制到剪贴板。网页版 Gemini 授权页直接粘贴。",
    "cli.password_paste": "网页版 Gemini 授权页输入上面这一串。",
    "cli.password_hint": "网页版 Gemini 授权页输入这一串。下次查看: gemini-hands password",
    "cli.url_after_start": "服务启动后才会有网页版 Gemini 用的 https 地址。",
    "cli.not_running": "现在没有在跑的 Gemini Hands HTTP。",
    "cli.stopped": "已停止 pid {pid}（{host}:{port}）",
    "cli.restart_hint": "正在跑的还是旧进程 pid {pid}。要让新配置生效: gemini-hands stop && gemini-hands serve",
    "cli.stdio_started": "MCP stdio 已启动。协议走 stdout，日志留在 stderr。",
    "cli.no_save": "没有保存配置，服务没有启动。",
    "cli.config_usage": "config 后面用 show、path 或 set",
    "cli.no_set_items": "没有要改的项。例如: gemini-hands config set language=en",
    "cli.opening_funnel": "正在开通 Tailscale Funnel…",
    "cli.opening_tunnel": "正在向 Cloudflare 申请临时隧道…",
    "cli.listening": "监听 {host}:{port}",
    "cli.port_in_use": "{preferred} 已被占用{extra}，改用 {port}。",
    "live.running": "已经在运行 pid {pid}，监听 {host}:{port}。\n{urls}\n不会再启一份。",
    "mode.local": "只给本机",
    "mode.tailscale": "Tailscale Funnel",
    "mode.cloudflare": "Cloudflare 隧道",
    "mode.public": "已有公网 HTTPS",
    "url.tailscale": "已有 Funnel 可填（可留空，启动时自动开通）",
    "url.cloudflare": "固定域名（可留空，启动时自动申请）",
    "url.public": "已经能打开的 https 根地址，不要带 /mcp",
    "placeholder.tailscale": "留空=启动时自动开通；或填 https://机器名.ts.net",
    "placeholder.cloudflare": "留空=自动申请 trycloudflare；或填 https://space.你的域名",
    "placeholder.public": "https://space.example.com",
    "missing_url.public": "把已经能打开的 https 根地址填进来，不要带 /mcp。",
    "guide.local": "这台机器只给本机客户端用。网页版 Gemini 连不过来。\n本机填 http://127.0.0.1:{port}/mcp，或把 gemini-hands stdio 配成子进程。",
    "guide.tailscale": "{missing}选这个之后不用自己开 Funnel。启动服务时会调用本机 tailscale funnel --bg {port}。\n本机仍监听 {listen}。网页版 Gemini 填启动后打印的 https://机器名.ts.net/mcp。\nFunnel 的主机名一般跟着这台机器在 tailnet 里的名字，不会每次变。\nGoogle 按主机名绑定 Connector，不要在同一个主机名下挂第二个测试服务。",
    "guide.cloudflare": "{missing}选这个之后不用自己申请。启动服务时会调用 cloudflared，开通 trycloudflare 临时隧道。\n不需要 Cloudflare 账号。网页版 Gemini 填启动后打印的 https://xxxx.trycloudflare.com/mcp。\n本机仍监听 {listen}。临时隧道的主机名每次启动都会变。\n已经有自己的域名才填下面；留空就自动开通。",
    "guide.public": "Gemini Hands 监听 0.0.0.0:{port}。443 和证书由你前面的反向代理负责，并把流量转到这个端口。\n填已经能在浏览器打开的 https 根地址。",
    "guide.missing_tailscale": "这台机器还没有 tailscale。各平台安装包: https://tailscale.com/download\n",
    "guide.missing_cloudflared": "还没有 cloudflared。启动时会报错退出，请先安装。https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/downloads/\n",
    "preview.listen": "本机监听 {host}:{port}",
    "preview.local_client": "本机客户端: http://127.0.0.1:{port}/mcp",
    "preview.workspace": "工作目录: {work}",
    "preview.gemini_no": "网页版 Gemini: 连不过来。",
    "preview.gemini_url": "网页版 Gemini 填这个: {url}/mcp",
    "preview.cloudflare_temp": "临时隧道的主机名每次启动都会变。网页版 Gemini 要用启动时打印的新地址。",
    "preview.cloudflare_auto": "启动后自动申请 trycloudflare 地址。网页版 Gemini 填那时打印的 https://xxxx.trycloudflare.com/mcp",
    "preview.tailscale_auto": "启动后自动开通 Funnel。网页版 Gemini 填那时打印的 https://机器名.ts.net/mcp",
    "preview.need_https": "网页版 Gemini 填这个: （先有 https 主机名）",
    "preview.port_int": "端口必须是整数。",
    "home.hint": "网页版 Gemini 授权页输入上面这一串。终端也可: gemini-hands password",
    "home.start": "启动服务",
    "home.edit": "修改配置",
    "form.title": "配置 Gemini Hands",
    "form.connect": "别人怎么连到这台机器",
    "form.port": "本机监听端口",
    "form.workspace": "工作目录（run_command 从这里开始）",
    "form.workspace_placeholder": "~ 或 /Users/你/项目",
    "form.url": "隧道的 https 地址，不要带 /mcp",
    "form.save_start": "保存并启动",
    "form.save": "只保存",
    "form.back": "返回",
    "form.cancel": "取消",
    "done.start": "启动服务",
    "done.done": "完成",
    "doctor.connect": "接法: {connect}",
    "doctor.stdio": "本机子进程:",
    "doctor.change": "改配置: gemini-hands setup   或   gemini-hands config set workspace=~/项目",
    "doctor.password": "主人密码: gemini-hands password（会复制到剪贴板）",
    "doctor.funnel_auto": "启动服务时会自动开通 Tailscale Funnel。",
    "doctor.funnel_current": "当前 Funnel: {url}",
    "doctor.funnel_none": "现在还没有 Funnel 地址。启动服务后会打印 https://机器名.ts.net/mcp。",
    "doctor.named_host": "使用你填的固定域名。服务不会另开 trycloudflare。",
    "doctor.trycloudflare": "启动服务时会自动申请 trycloudflare 临时隧道并保持它。不需要 Cloudflare 账号。",
    "doctor.missing_tailscale": "未找到 tailscale。{install}",
    "doctor.missing_cloudflared": "还没有 cloudflared。启动会因此退出。{install}",
    "doctor.public": "公网接法只负责监听。TLS 要由这台机器前面的反向代理终止，并把 https 流量转到 {host}:{port}。",
    "install.cloudflared": "先安装 cloudflared 并保证命令在 PATH 里。 macOS: brew install cloudflared。 Windows: winget install Cloudflare.cloudflared。 Linux 和其他系统见 https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/downloads/",
    "install.tailscale": "先安装并登录 Tailscale，然后再启动。 各平台安装包: https://tailscale.com/download",
    "err.no_config": "还没有配置文件: {path}",
    "err.config_not_json": "配置不是合法 JSON: {path}",
    "err.config_not_object": "配置必须是 JSON 对象: {path}",
    "err.connect": "connect 必须是 {modes} 之一，收到 {value}",
    "err.listen_port": "listenPort 必须是 1 到 65535 的整数，收到 {value}",
    "err.listen_host": "listenHost 必须是非空字符串",
    "err.public_type": "publicBaseUrl 必须是字符串",
    "err.hold_ms": "holdMs 必须是 500 到 55000 的整数，收到 {value}",
    "err.public_needs_https": "public 需要 https 主机名，不要带 /mcp",
    "err.remote_https": "给网页版 Gemini 的地址必须是 https",
    "err.workspace_path": "workspace 必须是目录路径",
    "err.set_pair": "要用 key=value，例如 workspace=~/项目。收到 {value}",
    "err.unknown_key": "不认识 {key}。可改: {known}",
    "err.field_int": "{field} 必须是整数，收到 {value}",
    "err.workspace_absolute": "工作目录必须是绝对路径，或用 ~ 表示家目录",
    "err.workspace_not_dir": "工作目录不是文件夹: {path}",
    "err.public_parse": "无法解析公网地址: {value}",
    "err.public_userinfo": "公网地址不能带用户名、查询参数或片段",
    "err.public_path": "公网地址不要带路径，MCP 路径由服务自己加 /mcp",
    "err.language": "language 必须是 zh 或 en，收到 {value}",
    "err.port_int": "端口必须是整数",
    "err.ports_busy": "{preferred} 起连续 30 个端口都被占用。占用 {preferred} 的是 {holder}。",
    "err.no_tailscale": "未找到 tailscale。当前接法是 Tailscale Funnel，启动前必须装好。{install}",
    "err.tailscale_call": "无法调用 tailscale。{error}",
    "err.tailscale_logged_out": "Tailscale 还没登录。打开 Tailscale 登录后再启动。",
    "err.funnel_failed": "开通 Tailscale Funnel 失败。{error}",
    "err.funnel_failed_plain": "开通 Tailscale Funnel 失败。",
    "err.funnel_no_url": "Tailscale Funnel 开了，但没有给出 https://…ts.net 地址。看 ~/.gemini-hands/tailscale.log",
    "err.funnel_not_ready": "Tailscale 没有就绪。打开应用并登录后再启动。{detail}",
    "err.funnel_status": "tailscale status 失败。",
    "err.funnel_acl": "后台还没打开 Funnel。到 Tailscale 管理后台打开 Funnel 和 HTTPS 证书后再启动。 https://login.tailscale.com/admin/dns",
    "err.no_cloudflared": "未找到 cloudflared。当前接法是 Cloudflare 隧道，启动前必须装好。{install}",
    "err.tunnel_timeout": "申请临时隧道超时。cloudflared 日志在 ~/.gemini-hands/cloudflared.log",
    "err.no_trycloudflare": "cloudflared 没有给出 trycloudflare 地址。看 cloudflared.log",
    "web.bad_password": "主人密码不对。",
    "web.hint": "密码在这台电脑上看：启动服务时终端会打印，或再跑 gemini-hands password。",
    "web.password": "主人密码",
    "web.enter": "进入",
    "web.error": "错误",
    "web.ok": "完成",
    "web.stop": "停止 {task}",
    "web.empty": "还没有调用。",
    "web.idle": "没有正在跑的命令。",
    "web.title": "调用记录",
    "web.time": "时间",
    "web.session": "会话",
    "web.tool": "工具",
    "web.args": "参数",
    "web.result": "结果",
    "web.output": "输出",
    "web.approvals": "待批准命令",
    "web.approve": "批准一次",
    "web.deny": "拒绝",
    "web.no_approvals": "没有待批准的破坏性命令。",
    "oauth.title": "授权 Gemini Hands",
    "oauth.expired": "这个授权请求已经过期。",
    "oauth.hint": "主人密码在这台电脑上看：启动服务时终端会打印，或再跑 gemini-hands password。",
    "oauth.password": "主人密码 / Owner password",
    "oauth.approve": "批准",
}

EN: dict[str, str] = {
    "cli.help": """Gemini Hands — local workspace MCP server (binds one workspace per process).

Supports stdio for Gemini Desktop / local MCP clients (recommended locally) and HTTP for local/remote web clients.
Automatically injects workspace root, AGENTS.md / CLAUDE.md, and .agents/skills into MCP instructions, and enables OS sandboxing for run_command (macOS Seatbelt / Linux bwrap with isolated writable HOME and virtual /tmp, degrading safely if unavailable or nested).

Commands:
  gemini-hands stdio --workspace <dir>     Start stdio MCP server (for Gemini Desktop / local MCP clients)
  gemini-hands serve [flags]               Start HTTP server from config.json (or pass --stdio)
  gemini-hands setup                       Open interactive setup TUI
  gemini-hands init --connect <mode>       Write config.json via CLI (local / tailscale / cloudflare / public)
  gemini-hands config [show|path|set]      Show or edit config (e.g. config set workspace=~/project)
  gemini-hands url                         Show HTTP MCP URL
  gemini-hands password                    Show owner approval password
  gemini-hands stop                        Stop running HTTP server
  gemini-hands doctor                      Inspect config and tunnel status
  gemini-hands version                     Print version
  gemini-hands help <command>              Show detailed flags and examples (e.g. help stdio, help serve)

Exposed 13 MCP tools:
  Files & search: read_file, write_file, edit_file, list_dir, grep_search, find_by_name
  Shell & tasks:  run_command, manage_task (list/status/send_input/kill)
  Code Mode:      execute, poll_execution, cancel_execution (batch await tools.* in Python subset)
  Metadata:       list_skills, server_info

Environment variables:
  GEMINI_HANDS_HOME            Override config directory (default ~/.gemini-hands)
  GEMINI_HANDS_AUDIT_LOG       JSONL audit log path, or off/none (default ~/.gemini-hands/audit.jsonl)
  GEMINI_HANDS_NO_SANDBOX=1    Disable OS sandbox (macOS Seatbelt / Linux bwrap); use static Confirm guard
  GEMINI_HANDS_SANDBOX_RO      Extra read-only host paths for sandbox (same as --sandbox-ro, path-list separated)
  GEMINI_HANDS_NO_LOGIN_PATH=1 Skip probing macOS/Unix login shell PATH
  GEMINI_HANDS_LANG            CLI language (en or zh)

Example MCP client config (stdio):
  {
    "mcpServers": {
      "gemini-hands": {
        "command": "gemini-hands",
        "args": ["stdio", "--workspace", "/abs/path/to/project"]
      }
    }
  }
""",
    "cli.init": "Write configuration from the command line",
    "cli.setup": "Open the setup UI and jump to editing",
    "cli.doctor": "Check the current connection mode",
    "cli.status": "Same as doctor",
    "cli.password": "Show the owner password",
    "cli.url": "Show the MCP URL for Gemini on the web",
    "cli.stop": "Stop the running HTTP server",
    "cli.config": "Show or change configuration",
    "cli.config_show": "Print the current configuration",
    "cli.config_path": "Print the config file path",
    "cli.config_set": "Change one or more fields without rewriting everything",
    "cli.config_pairs": "key=value, e.g. workspace=~/project language=zh",
    "cli.workspace_help": "Starting directory for run_command, default home",
    "cli.serve": "Start HTTP using the current config",
    "cli.serve_stdio": "Use stdin/stdout instead of a port",
    "cli.serve_setup": "Open the setup UI before starting",
    "cli.stdio": "Expose the same tools over stdin/stdout",
    "cli.written": "Wrote {path}",
    "cli.config_file": "Config file: {path}",
    "cli.password_label": "Owner password: {token}",
    "cli.password_reused": "(Reusing ~/.gemini-hands/auth.json; run gemini-hands password to see it again)",
    "cli.password_new": "Newly generated owner password:",
    "cli.password_copied": "Copied to the clipboard. Paste it on the Gemini authorization page.",
    "cli.password_paste": "Paste the line above on the Gemini authorization page.",
    "cli.password_hint": "Paste this on the Gemini authorization page. To see it later: gemini-hands password",
    "cli.url_after_start": "The https URL for Gemini on the web appears after the server starts.",
    "cli.not_running": "No Gemini Hands HTTP server is running.",
    "cli.stopped": "Stopped pid {pid} ({host}:{port})",
    "cli.restart_hint": "The running process pid {pid} still has the old config. To apply changes: gemini-hands stop && gemini-hands serve",
    "cli.stdio_started": "MCP stdio started. Protocol on stdout, logs on stderr.",
    "cli.no_save": "Configuration was not saved, so the server did not start.",
    "cli.config_usage": "Use config show, path, or set",
    "cli.no_set_items": "Nothing to change. Example: gemini-hands config set language=zh",
    "cli.opening_funnel": "Enabling Tailscale Funnel…",
    "cli.opening_tunnel": "Requesting a Cloudflare quick tunnel…",
    "cli.listening": "Listening {host}:{port}",
    "cli.port_in_use": "{preferred} is in use{extra}; using {port} instead.",
    "live.running": "Already running pid {pid}, listening {host}:{port}.\n{urls}\nNot starting a second copy.",
    "mode.local": "This machine only",
    "mode.tailscale": "Tailscale Funnel",
    "mode.cloudflare": "Cloudflare tunnel",
    "mode.public": "Existing public HTTPS",
    "url.tailscale": "Existing Funnel URL (optional; enabled on start)",
    "url.cloudflare": "Named hostname (optional; requested on start)",
    "url.public": "HTTPS origin that already opens in a browser, without /mcp",
    "placeholder.tailscale": "Empty = enable on start; or https://machine.ts.net",
    "placeholder.cloudflare": "Empty = request trycloudflare; or https://space.your.domain",
    "placeholder.public": "https://space.example.com",
    "missing_url.public": "Enter an HTTPS origin that already opens in a browser, without /mcp.",
    "guide.local": "This machine is for local clients only. Gemini on the web cannot connect.\nUse http://127.0.0.1:{port}/mcp locally, or run gemini-hands stdio as a subprocess.",
    "guide.tailscale": "{missing}You do not need to enable Funnel yourself. On start the app runs tailscale funnel --bg {port}.\nIt still listens on {listen}. Paste the printed https://machine.ts.net/mcp into Gemini on the web.\nThe Funnel hostname usually follows this machine's tailnet name and stays stable.\nGoogle binds connectors by hostname; do not hang a second test server on the same host.",
    "guide.cloudflare": "{missing}You do not need to request a tunnel yourself. On start the app runs cloudflared for a trycloudflare URL.\nNo Cloudflare account needed. Paste the printed https://xxxx.trycloudflare.com/mcp into Gemini on the web.\nIt still listens on {listen}. The temporary hostname changes every start.\nFill in the field below only if you already have a named host; leave it empty to auto-create.",
    "guide.public": "Gemini Hands listens on 0.0.0.0:{port}. Your reverse proxy terminates TLS on 443 and forwards here.\nEnter an HTTPS origin that already opens in a browser.",
    "guide.missing_tailscale": "tailscale is not installed. Downloads: https://tailscale.com/download\n",
    "guide.missing_cloudflared": "cloudflared is not installed. serve will exit until you install it. https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/downloads/\n",
    "preview.listen": "Listening {host}:{port}",
    "preview.local_client": "Local client: http://127.0.0.1:{port}/mcp",
    "preview.workspace": "Workspace: {work}",
    "preview.gemini_no": "Gemini on the web: cannot connect.",
    "preview.gemini_url": "Paste this into Gemini on the web: {url}/mcp",
    "preview.cloudflare_temp": "The temporary hostname changes every start. Gemini on the web needs the newly printed URL.",
    "preview.cloudflare_auto": "A trycloudflare URL is requested on start. Paste the printed https://xxxx.trycloudflare.com/mcp into Gemini on the web.",
    "preview.tailscale_auto": "Funnel is enabled on start. Paste the printed https://machine.ts.net/mcp into Gemini on the web.",
    "preview.need_https": "Paste this into Gemini on the web: (HTTPS hostname first)",
    "preview.port_int": "Port must be an integer.",
    "home.hint": "Paste the line above on the Gemini authorization page. Or run: gemini-hands password",
    "home.start": "Start server",
    "home.edit": "Edit config",
    "form.title": "Configure Gemini Hands",
    "form.connect": "How others reach this machine",
    "form.port": "Listen port",
    "form.workspace": "Workspace (run_command starts here)",
    "form.workspace_placeholder": "~ or /Users/you/project",
    "form.url": "Tunnel HTTPS origin, without /mcp",
    "form.save_start": "Save and start",
    "form.save": "Save only",
    "form.back": "Back",
    "form.cancel": "Cancel",
    "done.start": "Start server",
    "done.done": "Done",
    "doctor.connect": "Mode: {connect}",
    "doctor.stdio": "Local subprocess:",
    "doctor.change": "Edit config: gemini-hands setup   or   gemini-hands config set workspace=~/project",
    "doctor.password": "Owner password: gemini-hands password (copies to the clipboard)",
    "doctor.funnel_auto": "serve enables Tailscale Funnel automatically.",
    "doctor.funnel_current": "Current Funnel: {url}",
    "doctor.funnel_none": "No Funnel URL yet. serve will print https://machine.ts.net/mcp.",
    "doctor.named_host": "Using the named hostname you entered. serve will not open trycloudflare.",
    "doctor.trycloudflare": "serve requests a trycloudflare tunnel and keeps it. No Cloudflare account needed.",
    "doctor.missing_tailscale": "tailscale not found. {install}",
    "doctor.missing_cloudflared": "cloudflared is not installed. serve will exit because of this. {install}",
    "doctor.public": "Public mode only listens. TLS must be terminated by a reverse proxy in front of this machine, forwarding HTTPS to {host}:{port}.",
    "install.cloudflared": "Install cloudflared and keep it on PATH. macOS: brew install cloudflared. Windows: winget install Cloudflare.cloudflared. Linux and others: https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/downloads/",
    "install.tailscale": "Install and sign in to Tailscale, then start. Downloads: https://tailscale.com/download",
    "err.no_config": "No config file yet: {path}",
    "err.config_not_json": "Config is not valid JSON: {path}",
    "err.config_not_object": "Config must be a JSON object: {path}",
    "err.connect": "connect must be one of {modes}, got {value}",
    "err.listen_port": "listenPort must be an integer from 1 to 65535, got {value}",
    "err.listen_host": "listenHost must be a non-empty string",
    "err.public_type": "publicBaseUrl must be a string",
    "err.hold_ms": "holdMs must be an integer from 500 to 55000, got {value}",
    "err.public_needs_https": "public needs an HTTPS hostname, without /mcp",
    "err.remote_https": "The URL for Gemini on the web must be https",
    "err.workspace_path": "workspace must be a directory path",
    "err.set_pair": "Use key=value, e.g. workspace=~/project. Got {value}",
    "err.unknown_key": "Unknown {key}. You can set: {known}",
    "err.field_int": "{field} must be an integer, got {value}",
    "err.workspace_absolute": "Workspace must be an absolute path, or ~ for the home directory",
    "err.workspace_not_dir": "Workspace is not a directory: {path}",
    "err.public_parse": "Cannot parse public URL: {value}",
    "err.public_userinfo": "Public URL cannot include a username, query, or fragment",
    "err.public_path": "Public URL should not include a path; the server adds /mcp",
    "err.language": "language must be zh or en, got {value}",
    "err.port_int": "Port must be an integer",
    "err.ports_busy": "All 30 ports from {preferred} are in use. {preferred} is held by {holder}.",
    "err.no_tailscale": "tailscale not found. The current mode is Tailscale Funnel; install it before starting. {install}",
    "err.tailscale_call": "Cannot run tailscale. {error}",
    "err.tailscale_logged_out": "Tailscale is signed out. Open the app, sign in, then start again.",
    "err.funnel_failed": "Failed to enable Tailscale Funnel. {error}",
    "err.funnel_failed_plain": "Failed to enable Tailscale Funnel.",
    "err.funnel_no_url": "Tailscale Funnel is on, but no https://…ts.net URL was returned. See ~/.gemini-hands/tailscale.log",
    "err.funnel_not_ready": "Tailscale is not ready. Open the app, sign in, then start again. {detail}",
    "err.funnel_status": "tailscale status failed.",
    "err.funnel_acl": "Funnel is not enabled in the admin console. Turn on Funnel and HTTPS certificates, then start again. https://login.tailscale.com/admin/dns",
    "err.no_cloudflared": "cloudflared not found. The current mode is Cloudflare tunnel; install it before starting. {install}",
    "err.tunnel_timeout": "Timed out requesting a quick tunnel. cloudflared logs are in ~/.gemini-hands/cloudflared.log",
    "err.no_trycloudflare": "cloudflared did not print a trycloudflare URL. See cloudflared.log",
    "web.bad_password": "Owner password was not accepted.",
    "web.hint": "The password is on this computer: it is printed when the server starts, or run gemini-hands password.",
    "web.password": "Owner password",
    "web.enter": "Enter",
    "web.error": "error",
    "web.ok": "ok",
    "web.stop": "Stop {task}",
    "web.empty": "No calls yet.",
    "web.idle": "No running commands.",
    "web.title": "Call log",
    "web.time": "Time",
    "web.session": "Session",
    "web.tool": "Tool",
    "web.args": "Args",
    "web.result": "Result",
    "web.output": "Output",
    "web.approvals": "Pending approvals",
    "web.approve": "Approve once",
    "web.deny": "Deny",
    "web.no_approvals": "No destructive commands waiting for approval.",
    "oauth.title": "Authorize Gemini Hands",
    "oauth.expired": "This approval request has expired.",
    "oauth.hint": "The owner password is on this computer: it is printed when the server starts, or run gemini-hands password.",
    "oauth.password": "Owner password",
    "oauth.approve": "Approve",
}


def current_language() -> str:
    return _language


def set_language(language: str | None) -> str:
    global _language
    text = (language or "").strip().lower()
    _language = text if text in LANGUAGES else DEFAULT_LANGUAGE
    return _language


def peek_language(env: dict[str, str] | None = None) -> str:
    source = os.environ if env is None else env
    override = (source.get("GEMINI_HANDS_LANG") or "").strip().lower()
    if override in LANGUAGES:
        return override
    from gemini_hands.config import config_path

    path = config_path(env)
    if path.exists():
        try:
            raw = json.loads(path.read_text(encoding="utf-8"))
        except (OSError, json.JSONDecodeError):
            raw = None
        if isinstance(raw, dict):
            text = str(raw.get("language") or "").strip().lower()
            if text in LANGUAGES:
                return text
    return DEFAULT_LANGUAGE


def activate_language(env: dict[str, str] | None = None) -> str:
    return set_language(peek_language(env))


def apply_config_language(language: str | None, env: dict[str, str] | None = None) -> str:
    """Apply ``language`` from config unless ``GEMINI_HANDS_LANG`` overrides it."""
    source = os.environ if env is None else env
    override = (source.get("GEMINI_HANDS_LANG") or "").strip().lower()
    if override in LANGUAGES:
        return set_language(override)
    return set_language(language)


def t(key: str, *, language: str | None = None, **kwargs: object) -> str:
    lang = language or current_language()
    table = EN if lang == "en" else ZH
    text = table.get(key) or ZH.get(key) or key
    if kwargs:
        return text.format(**kwargs)
    return text
