import Gio from 'gi://Gio';
import GLib from 'gi://GLib';
import St from 'gi://St';
import * as Main from 'resource:///org/gnome/shell/ui/main.js';
import * as PanelMenu from 'resource:///org/gnome/shell/ui/panelMenu.js';
import type * as PopupMenu from 'resource:///org/gnome/shell/ui/popupMenu.js';
import {Extension} from 'resource:///org/gnome/shell/extensions/extension.js';
import {Client, runtimePath} from './lib/client.js';
import {Indicator} from './ui/indicator.js';
import {Popup} from './ui/popup.js';

export default class OkyeameExtension extends Extension {
    _button: PanelMenu.Button | null = null;
    _client: Client | null = null;
    _popup: Popup | null = null;
    _indicator: Indicator | null = null;
    _timer: number | null = null;

    override enable() {
        this._button = new PanelMenu.Button(0.5, 'Okyeame', false);
        this._button.add_child(
            new St.Icon({
                gicon: Gio.icon_new_for_string(`${this.path}/tray.png`),
                style_class: 'system-status-icon',
            }),
        );
        const menu = this._button.menu as PopupMenu.PopupMenu;
        // Inline styles win over shell themes and other extensions' stylesheets.
        // The shell's own box and arrow are blanked; the white card is ours.
        menu.actor.set_style(
            '-arrow-rise: 0px; -arrow-background-color: transparent; ' +
                '-arrow-border-width: 0px; -arrow-border-color: transparent; -boxpointer-gap: 8px; box-shadow: none;',
        );
        menu.box.set_style(
            'background-color: transparent; border: none; box-shadow: none; ' +
                'padding: 0; margin: 0;',
        );
        this._client = new Client();
        this._popup = new Popup(menu, this._client);
        menu.box.add_child(this._popup.actor);
        menu.connect('open-state-changed', (_m, open) => {
            if (open) this._popup?.open();
            else this._popup?.close();
            return undefined;
        });
        Main.panel.addToStatusArea('okyeame', this._button);

        this._indicator = new Indicator();
        this._popup.onStop = () => this._indicator?.show(false);
        this._timer = GLib.timeout_add(GLib.PRIORITY_DEFAULT, 150, () => {
            this._indicator!.show(this._recording());
            if (
                !this._popup!.warmed &&
                GLib.file_test(runtimePath('okyeame.sock'), GLib.FileTest.EXISTS)
            )
                this._popup!.warm();
            return GLib.SOURCE_CONTINUE;
        });
        GLib.file_set_contents(runtimePath('okyeame-extension'), '1');
    }

    _recording() {
        // A stale file must not leave the bars on after the app has gone.
        if (!GLib.file_test(runtimePath('okyeame.sock'), GLib.FileTest.EXISTS)) return false;
        try {
            const [, bytes] = GLib.file_get_contents(runtimePath('okyeame.state'));
            return new TextDecoder().decode(bytes).trim() === 'listening';
        } catch (_e) {
            return false;
        }
    }

    override disable() {
        if (this._timer) GLib.source_remove(this._timer);
        this._popup?.destroy();
        this._client?.destroy();
        this._indicator?.destroy();
        this._button?.destroy();
        this._button = this._popup = this._client = this._indicator = this._timer = null;
        GLib.unlink(runtimePath('okyeame-extension'));
    }
}
