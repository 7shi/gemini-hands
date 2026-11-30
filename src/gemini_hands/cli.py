from __future__ import annotations

import argparse
import atexit
import json
import sys

from gemini_hands.auth import copy_to_clipboard, ensure_owner_token, load_owner_token
from gemini_hands.config import (
    CONNECT_MODES,
    DEFAULT_PORT,
    Config,
    ConfigError,
    apply_updates,
    config_path,
    load_config,
    parse_set_pairs,
    resolve_endpoint,
    write_config,
)
from gemini_hands.doctor import doctor_report
from gemini_hands.i18n import DEFAULT_LANGUAGE, LANGUAGES, activate_language, apply_config_language, t
from gemini_hands.instance import AlreadyRunning, clear_instance, find_running_server, format_live, record_instance, stop_running_server
from gemini_hands.server import serve, serve_stdio
from gemini_hands.setup_flow import client_lines
from gemini_hands.tui import SetupApp
from gemini_hands.tunnel import bind_for_serve, needs_auto_tunnel, needs_funnel, require_tunnel_tools


def _parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        prog="gemini-hands",
        description=t("cli.help"),
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    sub = parser.add_subparsers(dest="command")

    init = sub.add_parser("init", help=t("cli.init"))
    init.add_argument("--connect", required=True, choices=CONNECT_MODES)
    init.add_argument("--public-url", default=None)
    init.add_argument("--port", type=int, default=DEFAULT_PORT)
    init.add_argument("--listen-host", default=None)
    init.add_argument("--workspace", default="~", help=t("cli.workspace_help"))
    init.add_argument("--language", choices=LANGUAGES, default=None)

    sub.add_parser("setup", help=t("cli.setup"))
    sub.add_parser("doctor", help=t("cli.doctor"))
    sub.add_parser("status", help=t("cli.status"))
    sub.add_parser("password", help=t("cli.password"))
    sub.add_parser("url", help=t("cli.url"))
    sub.add_parser("stop", help=t("cli.stop"))

    config_parser = sub.add_parser("config", help=t("cli.config"))
    config_sub = config_parser.add_subparsers(dest="config_command")
    config_sub.add_parser("show", help=t("cli.config_show"))
    config_sub.add_parser("path", help=t("cli.config_path"))
    setter = config_sub.add_parser("set", help=t("cli.config_set"))
    setter.add_argument("pairs", nargs="*", help=t("cli.config_pairs"))
    setter.add_argument("--connect", choices=CONNECT_MODES)
    setter.add_argument("--public-url", default=None)
    setter.add_argument("--port", type=int, default=None)
    setter.add_argument("--listen-host", default=None)
    setter.add_argument("--workspace", default=None)
    setter.add_argument("--hold-ms", type=int, default=None)
    setter.add_argument("--language", choices=LANGUAGES, default=None)

    serve_parser = sub.add_parser("serve", help=t("cli.serve"))
    serve_parser.add_argument("--stdio", action="store_true", help=t("cli.serve_stdio"))
    serve_parser.add_argument("--setup", action="store_true", help=t("cli.serve_setup"))
    sub.add_parser("stdio", help=t("cli.stdio"))
    return parser


def main(argv: list[str] | None = None) -> None:
    activate_language()
    parser = _parser()
    args = parser.parse_args(argv)
    try:
        if args.command in {None, "setup"}:
            if args.command is None and not sys.stdin.isatty():
                parser.print_help(sys.stderr)
                raise SystemExit(2)
            run_tui(edit=args.command == "setup")
        elif args.command == "init":
            run_init(args)
        elif args.command in {"doctor", "status"}:
            code, text = doctor_report()
            print(text)
            raise SystemExit(code)
        elif args.command == "password":
            print_password()
        elif args.command == "url":
            print_urls()
        elif args.command == "stop":
            stop_server()
        elif args.command == "config":
            run_config(args)
        elif args.command == "serve":
            if args.stdio:
                run_stdio()
            elif args.setup:
                run_tui(edit=True, start_if_saved=True)
            else:
                run_serve()
        elif args.command == "stdio":
            run_stdio()
    except ConfigError as error:
        print(error, file=sys.stderr)
        raise SystemExit(1) from error


def _use(config: Config) -> Config:
    apply_config_language(config.language)
    return config


def run_tui(*, edit: bool = False, start_if_saved: bool = False) -> None:
    existing = None
    try:
        existing = _use(load_config())
    except ConfigError:
        existing = None
    result = SetupApp(existing, edit=edit).run()
    if result is None:
        return
    _use(result.config)
    _print_saved(result)
    if result.start or start_if_saved:
        run_http(result.config)


def run_init(args: argparse.Namespace) -> None:
    config = _validated(
        Config(
            connect=args.connect,
            listen_port=args.port,
            public_base_url=args.public_url,
            listen_host=args.listen_host,
            workspace=args.workspace,
            language=args.language or DEFAULT_LANGUAGE,
        )
    )
    path = write_config(_use(config))
    token, created = ensure_owner_token()
    print(t("cli.written", path=path))
    print("\n".join(client_lines(config)))
    _print_restart_hint()
    print(t("cli.password_label", token=token))
    if not created:
        print(t("cli.password_reused"))


def run_config(args: argparse.Namespace) -> None:
    action = args.config_command or "show"
    if action == "path":
        print(config_path())
        return
    if action == "show":
        print_config()
        return
    if action == "set":
        run_config_set(args)
        return
    raise ConfigError(t("cli.config_usage"))


def print_config() -> None:
    config = _use(load_config())
    print(t("cli.config_file", path=config_path()))
    print("\n".join(client_lines(config)))
    print(json.dumps(config.to_json(), indent=2, ensure_ascii=False))
    live = find_running_server(config)
    if live is not None:
        print("")
        print(format_live(live))


def run_config_set(args: argparse.Namespace) -> None:
    updates = parse_set_pairs(args.pairs)
    if args.connect is not None:
        updates["connect"] = args.connect
    if args.port is not None:
        updates["listenPort"] = args.port
    if args.workspace is not None:
        updates["workspace"] = args.workspace
    if args.listen_host is not None:
        updates["listenHost"] = args.listen_host or None
    if args.public_url is not None:
        updates["publicBaseUrl"] = args.public_url or None
    if args.hold_ms is not None:
        updates["holdMs"] = args.hold_ms
    if args.language is not None:
        updates["language"] = args.language
    if not updates:
        raise ConfigError(t("cli.no_set_items"))
    config = _use(apply_updates(load_config(), updates))
    path = write_config(config)
    print(t("cli.written", path=path))
    print("\n".join(client_lines(config)))
    _print_restart_hint()


def print_password() -> None:
    try:
        _use(load_config())
    except ConfigError:
        pass
    token, created = ensure_owner_token()
    if created:
        print(t("cli.password_new"))
    print(token)
    if copy_to_clipboard(token):
        print(t("cli.password_copied"), file=sys.stderr)
    else:
        print(t("cli.password_paste"), file=sys.stderr)


def print_urls() -> None:
    config = _use(load_config())
    endpoint = resolve_endpoint(config)
    live = find_running_server(config)
    urls = live.mcp_urls if live is not None else endpoint.mcp_urls
    public = [url for url in urls if url.startswith("https://")]
    if public:
        print(public[-1])
        return
    print(urls[0])
    if config.connect != "local":
        print(t("cli.url_after_start"), file=sys.stderr)


def stop_server() -> None:
    config = None
    try:
        config = _use(load_config())
    except ConfigError:
        pass
    live = stop_running_server(config)
    if live is None:
        print(t("cli.not_running"))
        return
    print(t("cli.stopped", pid=live.pid, host=live.listen_host, port=live.listen_port))


def _print_restart_hint() -> None:
    live = find_running_server()
    if live is None:
        return
    print(t("cli.restart_hint", pid=live.pid))


def _validated(config: Config) -> Config:
    from gemini_hands.config import parse_config

    return parse_config(config.to_json())


def run_stdio() -> None:
    print(t("cli.stdio_started"), file=sys.stderr)
    try:
        config = _use(load_config())
        serve_stdio(config.hold_ms, config.workspace)
    except ConfigError:
        serve_stdio(45_000)


def _config_for_serve() -> Config:
    path = config_path()
    if path.exists():
        return _use(load_config())
    if not sys.stdin.isatty():
        raise ConfigError(t("err.no_config", path=path))
    result = SetupApp(None).run()
    if result is None:
        raise ConfigError(t("cli.no_save"))
    _use(result.config)
    _print_saved(result)
    return result.config


def _print_saved(result) -> None:
    print(t("cli.written", path=result.path))
    print("\n".join(client_lines(result.config)))
    print(t("cli.password_label", token=result.token))
    _print_restart_hint()


def _print_listen(config) -> None:
    endpoint = resolve_endpoint(config)
    print(t("cli.listening", host=endpoint.listen_host, port=endpoint.listen_port))
    print("\n".join(client_lines(config)))
    _print_password_line()


def _print_password_line() -> None:
    print(t("cli.password_label", token=load_owner_token()))
    print(t("cli.password_hint"))


def run_http(config: Config) -> None:
    _use(config)
    live = find_running_server(config)
    if live is not None:
        print(format_live(live))
        _print_password_line()
        return
    try:
        require_tunnel_tools(config)
        if needs_funnel(config):
            print(t("cli.opening_funnel"))
        elif needs_auto_tunnel(config):
            print(t("cli.opening_tunnel"))
        bound = bind_for_serve(config)
    except AlreadyRunning as error:
        print(format_live(error.live))
        _print_password_line()
        return
    record_instance(bound.config)
    atexit.register(clear_instance)
    _print_listen(bound.config)
    serve(bound.config, bound.sock)


def run_serve() -> None:
    run_http(_config_for_serve())
