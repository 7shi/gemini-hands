from __future__ import annotations

from textual.app import App, ComposeResult
from textual.containers import Horizontal, VerticalScroll
from textual.screen import Screen
from textual.widgets import Button, Input, Label, RadioButton, RadioSet, Static

from gemini_hands.auth import ensure_owner_token, load_owner_token
from gemini_hands.config import Config, ConfigError, config_path, write_config
from gemini_hands.i18n import current_language, set_language, t
from gemini_hands.setup_flow import (
    SetupResult,
    client_lines,
    config_from_form,
    default_port_text,
    default_workspace_text,
    mode_guide,
    mode_labels,
    preview_text,
    url_label,
    url_placeholder,
)


class SetupApp(App[SetupResult | None]):
    """Choose a connection, save it, and optionally start the server."""

    CSS = """
    Screen { padding: 1 2; }
    #title { text-style: bold; margin-bottom: 1; }
    #error { color: $error; height: auto; }
    #hint { color: $text-muted; height: auto; margin: 1 0; }
    #preview { height: auto; margin: 1 0; border: solid $accent; padding: 1; }
    #summary { height: auto; margin-bottom: 1; }
    Horizontal { height: auto; }
    Button { margin-right: 1; margin-top: 1; }
    """

    def __init__(self, existing: Config | None = None, *, edit: bool = False) -> None:
        super().__init__()
        self.existing = existing
        self.edit = edit

    def on_mount(self) -> None:
        if self.existing is not None:
            set_language(self.existing.language)
        if self.existing is None or self.edit:
            self.push_screen(FormScreen(self.existing, back=False))
            return
        self.push_screen(HomeScreen(self.existing))


class HomeScreen(Screen[None]):
    def __init__(self, config: Config) -> None:
        super().__init__()
        self.config = config

    def compose(self) -> ComposeResult:
        lang = self.config.language
        yield Static("Gemini Hands", id="title")
        yield Static("\n".join(client_lines(self.config)), id="summary")
        yield Static(t("cli.password_label", language=lang, token=load_owner_token()), id="password")
        yield Static(t("home.hint", language=lang), id="hint")
        yield Horizontal(
            Button(t("home.start", language=lang), id="start", variant="primary"),
            Button(t("home.edit", language=lang), id="reconfigure"),
        )

    def on_button_pressed(self, event: Button.Pressed) -> None:
        if event.button.id == "start":
            self.app.exit(SetupResult(self.config, True, False, load_owner_token(), config_path()))
            return
        self.app.push_screen(FormScreen(self.config, back=True))


class FormScreen(Screen[None]):
    def __init__(self, existing: Config | None, *, back: bool = False) -> None:
        super().__init__()
        self.existing = existing
        self.back = back

    def compose(self) -> ComposeResult:
        selected = self.existing.connect if self.existing else "local"
        language = self.existing.language if self.existing else current_language()
        yield Static(t("form.title", language=language), id="title")
        with VerticalScroll():
            yield Label("语言 / Language", id="language-label")
            yield RadioSet(
                RadioButton("中文", id="zh", value=language == "zh"),
                RadioButton("English", id="en", value=language == "en"),
                id="language",
            )
            yield Label(t("form.connect", language=language), id="connect-label")
            yield RadioSet(
                *[RadioButton(label, id=mode, value=mode == selected) for mode, label in mode_labels(language)],
                id="mode",
            )
            yield Label(t("form.port", language=language), id="port-label")
            yield Input(value=default_port_text(self.existing), id="port")
            yield Label(t("form.workspace", language=language), id="workspace-label")
            yield Input(
                value=default_workspace_text(self.existing),
                placeholder=t("form.workspace_placeholder", language=language),
                id="workspace",
            )
            yield Static("", id="hint")
            yield Label(t("form.url", language=language), id="url-label")
            yield Input(
                value=self.existing.public_base_url or "" if self.existing else "",
                placeholder="https://host",
                id="public-url",
            )
            yield Static("", id="preview")
            yield Static("", id="error")
        yield Horizontal(
            Button(t("form.save_start", language=language), id="save-start", variant="primary"),
            Button(t("form.save", language=language), id="save"),
            Button(t("form.back" if self.back else "form.cancel", language=language), id="back"),
        )

    def on_mount(self) -> None:
        self._apply_language()

    def on_radio_set_changed(self, event: RadioSet.Changed) -> None:
        if event.radio_set.id == "language":
            self._apply_language()
            return
        pressed = event.pressed.id if event.pressed is not None else "local"
        self._sync_mode(pressed or "local")

    def on_input_changed(self) -> None:
        self._refresh_preview()

    def on_button_pressed(self, event: Button.Pressed) -> None:
        if event.button.id == "back":
            if self.back:
                self.app.pop_screen()
            else:
                self.app.exit(None)
            return
        if event.button.id in {"save", "save-start"}:
            self._save(start=event.button.id == "save-start")

    def _save(self, start: bool) -> None:
        language = self._selected_language()
        set_language(language)
        try:
            config = config_from_form(
                self._selected_mode(),
                self.query_one("#port", Input).value,
                self.query_one("#public-url", Input).value,
                self.existing.hold_ms if self.existing else 45_000,
                self.query_one("#workspace", Input).value,
                language,
                listen_host=self.existing.listen_host if self.existing else None,
            )
        except ConfigError as error:
            self.query_one("#error", Static).update(str(error))
            return
        path = write_config(config)
        token, created = ensure_owner_token()
        result = SetupResult(config, start, created, token, path)
        if start:
            self.app.exit(result)
            return
        self.app.push_screen(DoneScreen(result))

    def _selected_mode(self) -> str:
        pressed = self.query_one("#mode", RadioSet).pressed_button
        if pressed is None or not pressed.id:
            return "local"
        return pressed.id

    def _selected_language(self) -> str:
        pressed = self.query_one("#language", RadioSet).pressed_button
        if pressed is None or pressed.id not in {"zh", "en"}:
            return current_language()
        return pressed.id

    def _apply_language(self) -> None:
        language = self._selected_language()
        set_language(language)
        self.query_one("#title", Static).update(t("form.title", language=language))
        self.query_one("#connect-label", Label).update(t("form.connect", language=language))
        self.query_one("#port-label", Label).update(t("form.port", language=language))
        self.query_one("#workspace-label", Label).update(t("form.workspace", language=language))
        self.query_one("#workspace", Input).placeholder = t("form.workspace_placeholder", language=language)
        self.query_one("#save-start", Button).label = t("form.save_start", language=language)
        self.query_one("#save", Button).label = t("form.save", language=language)
        self.query_one("#back", Button).label = t("form.back" if self.back else "form.cancel", language=language)
        for mode, label in mode_labels(language):
            self.query_one(f"#{mode}", RadioButton).label = label
        self._sync_mode(self._selected_mode())

    def _sync_mode(self, mode: str) -> None:
        language = self._selected_language()
        remote = mode != "local"
        self.query_one("#url-label").display = remote
        self.query_one("#public-url").display = remote
        if remote:
            self.query_one("#url-label", Label).update(url_label(mode, language))
            self.query_one("#public-url", Input).placeholder = url_placeholder(mode, language)
        try:
            port = int(self.query_one("#port", Input).value.strip())
        except ValueError:
            port = 7676
        self.query_one("#hint", Static).update(mode_guide(mode, port, language))
        self._refresh_preview()

    def _refresh_preview(self) -> None:
        self.query_one("#preview", Static).update(
            preview_text(
                self._selected_mode(),
                self.query_one("#port", Input).value,
                self.query_one("#public-url", Input).value,
                self.query_one("#workspace", Input).value,
                language=self._selected_language(),
            )
        )


class DoneScreen(Screen[None]):
    def __init__(self, result: SetupResult) -> None:
        super().__init__()
        self.result = result

    def compose(self) -> ComposeResult:
        lang = self.result.config.language
        lines = [
            t("cli.written", language=lang, path=self.result.path),
            *client_lines(self.result.config),
            t("cli.password_label", language=lang, token=self.result.token),
            t("cli.password_hint", language=lang),
        ]
        yield Static("\n".join(lines), id="summary")
        yield Horizontal(
            Button(t("done.start", language=lang), id="start", variant="primary"),
            Button(t("done.done", language=lang), id="done"),
        )

    def on_button_pressed(self, event: Button.Pressed) -> None:
        start = event.button.id == "start"
        self.app.exit(
            SetupResult(
                self.result.config,
                start,
                self.result.created,
                self.result.token,
                self.result.path,
            )
        )
