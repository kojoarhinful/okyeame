// The pop-up under the top-bar icon: its state and layout. Screens live in screens/.
import Clutter from 'gi://Clutter';
import Gio from 'gi://Gio';
import GLib from 'gi://GLib';
import St from 'gi://St';
import type {PopupMenu} from 'resource:///org/gnome/shell/ui/popupMenu.js';
import type {AppState, Meeting, Summary} from '../types.js';
import {Client, type ClientError} from '../lib/client.js';
import {drawSummary} from './screens/summary.js';
import {drawTranscript, type Line, type ListView} from './screens/transcript.js';
import {dots, label, vbox} from './widgets.js';
import {showSplash} from './screens/splash.js';
import {drawHome} from './screens/home.js';
import {drawChrome} from './screens/chrome.js';
import {openMail} from './screens/mail.js';
import {submit, drawAsk} from './screens/ask.js';
import {refresh, prefetch} from './refresh.js';

// The scroll view as older and newer GNOME versions offer it.
interface LegacyScroll {
    add_actor(child: St.Widget): void;
    vadjustment?: St.Adjustment;
    vscroll: {adjustment: St.Adjustment};
}

export class Popup {
    // Set by the extension, to hide the pointer bars the moment Stop is pressed.
    onStop?: () => void;
    warmed = false;
    actor: St.BoxLayout;
    _menu: PopupMenu;
    _client: Client;
    _state: AppState;
    _view: string;
    _id: string;
    _tab: string;
    _timer: number;
    _gen: number;
    _fast = 0;
    _wait = 0;
    _scrollTimer = 0;
    _header: St.BoxLayout;
    _tabs: St.BoxLayout;
    _message: St.Label;
    _list: St.BoxLayout;
    _scroll: St.ScrollView;
    _entry: St.Entry;
    _footer: St.BoxLayout;
    _chart: St.BoxLayout;
    _off: St.BoxLayout;
    _hint: St.Label;
    _desk: Gio.Settings;
    _deskId: number;
    _seen: Map<string, Meeting>;
    _cache: Summary[] | null;
    _meetings: Summary[] | null = null;
    _meeting: Meeting | null = null;
    _lines: Line[] = [];
    _stamp = '';
    _chrome = '';
    _mode = '';
    _dark = false;
    _hold = false;
    _built = false;
    _busy = false;
    _stale = false;
    _bye = false;
    _dead = false;
    _offline = false;
    _starting = false;
    _pending = '';
    _typing: string | number = '';
    _before: Set<string> = new Set();
    _startedAt = 0;
    _lastTo = '';
    _dialogFocus: Clutter.Actor | null = null;

    constructor(menu: PopupMenu, client: Client) {
        this._menu = menu;
        this._client = client;
        this._state = {};
        this._view = 'home';
        this._id = '';
        this._tab = 'transcript';
        this._timer = 0;
        this._gen = 0;

        this.actor = vbox({style_class: 'ok-root'});
        this._header = new St.BoxLayout({style_class: 'ok-header'});
        this._tabs = new St.BoxLayout({style_class: 'ok-tabs', x_expand: true});
        this._message = label('', 'ok-error', {visible: false});
        this._list = vbox({style_class: 'ok-list'});
        this._scroll = new St.ScrollView({
            style_class: 'ok-scroll',
            x_expand: true,
            y_expand: true,
            hscrollbar_policy: St.PolicyType.NEVER,
            overlay_scrollbars: true,
        });
        if (this._scroll.set_child) this._scroll.set_child(this._list);
        else (this._scroll as unknown as LegacyScroll).add_actor(this._list); // GNOME 45
        this._entry = new St.Entry({style_class: 'ok-entry', x_expand: true, can_focus: true});
        this._entry.clutter_text.connect('activate', () => submit(this));
        this._entry.clutter_text.connect('text-changed', () => {
            if (this._view === 'home') drawHome(this);
        });
        this._footer = new St.BoxLayout({style_class: 'ok-footer'});
        this._chart = vbox({style_class: 'ok-chart', y_expand: false});
        for (const child of [
            this._header,
            this._tabs,
            this._message,
            this._chart,
            this._scroll,
            this._entry,
            this._footer,
        ])
            this.actor.add_child(child);
        // Shown in place of everything else while Okyeame is off.
        this._off = vbox({style_class: 'ok-splash', y_expand: true, visible: false});
        this.actor.add_child(this._off);

        // Our own hint and inline colours, so a shell theme cannot hide the field.
        this._hint = new St.Label();
        this._entry.hint_actor = this._hint;
        this._entry.clutter_text.connect('key-focus-in', () => this._paintEntry());
        this._entry.clutter_text.connect('key-focus-out', () => this._paintEntry());
        this._desk = new Gio.Settings({schema_id: 'org.gnome.desktop.interface'});
        this._deskId = this._desk.connect('changed::color-scheme', () => this._theme());
        this._theme();
        this._seen = new Map();
        this._cache = this._loadList();
    }

    _theme() {
        this._dark = this._desk.get_string('color-scheme') === 'prefer-dark';
        this.actor[this._dark ? 'add_style_class_name' : 'remove_style_class_name']('ok-dark');
        this.actor.set_style(
            `background-color: ${this._dark ? '#242428' : '#ffffff'}; ` +
                `color: ${this._dark ? '#ececf0' : '#2b2b2f'}; border-radius: 22px; ` +
                'box-shadow: none;',
        );
        this._paintEntry();
    }

    _paintEntry(entry: St.Entry = this._entry, hint: St.Label = this._hint) {
        const focus = global.stage.get_key_focus() === entry.clutter_text;
        const [bg, fg, muted] = this._dark
            ? ['#35353b', '#ececf0', '#a2a2aa']
            : ['#f1f1f3', '#2b2b2f', '#77777d'];
        entry.set_style(
            `background-color: ${bg}; color: ${fg}; caret-color: ${fg}; ` +
                `border: 2px solid ${focus ? '#2f7cf6' : bg}; border-radius: 14px; padding: 8px 12px; box-shadow: none;`,
        );
        hint.set_style(`color: ${muted};`);
        (entry.get_primary_icon() as St.Icon | null)?.set_style(
            `color: ${muted}; margin-right: 6px;`,
        );
    }

    open() {
        if (this._offline) showSplash(this, 'off');
        else this._reopen();
        this._timer ||= GLib.timeout_add(GLib.PRIORITY_DEFAULT, 500, () => {
            refresh(this);
            return GLib.SOURCE_CONTINUE;
        });
    }

    // Keep what is already drawn, and only update it, so nothing blinks or waits.
    _reopen() {
        // A question left open stays open, with whatever was typed in it.
        if (this._hold) {
            global.stage.set_key_focus(this._dialogFocus);
            return;
        }
        if (!this._built || this._mode) {
            const live = this._state.meeting;
            this._show(live ? 'meeting' : this._view, live || this._id);
            return;
        }
        this._gen++;
        this._busy = false;
        this._stale = true;
        refresh(this);
        global.stage.set_key_focus(this._entry.clutter_text);
    }

    // The meeting list is saved, so it is there straight after logging in.
    _saveList() {
        const dir = GLib.build_filenamev([GLib.get_user_cache_dir(), 'okyeame']);
        try {
            GLib.mkdir_with_parents(dir, 0o700);
            GLib.file_set_contents(`${dir}/meetings.json`, JSON.stringify(this._cache ?? []));
        } catch (_e) {
            // Without the saved copy the list is simply fetched again.
        }
    }

    _loadList() {
        try {
            const [, bytes] = GLib.file_get_contents(
                GLib.build_filenamev([GLib.get_user_cache_dir(), 'okyeame', 'meetings.json']),
            );
            const saved = JSON.parse(new TextDecoder().decode(bytes));
            return Array.isArray(saved) ? saved : null;
        } catch (_e) {
            return null;
        }
    }

    // Fetch in the background, before the popup is first opened.
    async warm() {
        this.warmed = true;
        try {
            const data = await this._client.call<{meetings?: Summary[]}>('/api/meetings');
            if (this._dead) return;
            this._cache = data.meetings ?? [];
            this._saveList();
            await prefetch(this, this._cache!.slice(0, 10));
        } catch (_e) {
            // The app is not running yet. Opening the popup will fetch.
        }
    }

    close() {
        if (this._timer) GLib.source_remove(this._timer);
        this._timer = 0;
        if (this._fast) GLib.source_remove(this._fast);
        this._fast = 0;
        this._clearWait();
        if (this._scrollTimer) GLib.source_remove(this._scrollTimer);
        this._scrollTimer = 0;
        this._bye = false;
    }

    destroy() {
        this.close();
        this._desk.disconnect(this._deskId);
        this._gen++;
        this._dead = true;
    }

    _clearWait() {
        if (this._wait) GLib.source_remove(this._wait);
        this._wait = 0;
    }

    _later(ms: number, fn: () => void) {
        this._clearWait();
        this._wait = GLib.timeout_add(GLib.PRIORITY_DEFAULT, ms, () => {
            this._wait = 0;
            fn();
            return GLib.SOURCE_REMOVE;
        });
    }

    _show(view: string, id = '') {
        this._mode = '';
        this._hold = false;
        this._off.visible = false;
        this._scroll.visible = this._entry.visible = this._footer.visible = true;
        if (view !== this._view || id !== this._id) {
            this._tab = 'transcript';
            this._entry.text = '';
            this._pending = '';
            this._error('');
        }
        this._view = view;
        this._id = id;
        this._gen++;
        this._busy = false;
        this._meetings = null;
        this._meeting = this._seen.get(id) ?? null;
        this._stale = !!this._meeting;
        this._stamp = this._chrome = '';
        this._list.destroy_all_children();
        this._lines = [];
        const home = view === 'home';
        const ready = view === 'ready';
        this._hint.text = home
            ? 'Search meetings'
            : ready
              ? 'Title (optional)'
              : 'Ask about this meeting';
        this._entry.set_primary_icon(
            home ? new St.Icon({icon_name: 'system-search-symbolic', icon_size: 15}) : null,
        );
        if (home) this.actor.set_child_at_index(this._entry, 0);
        else this.actor.set_child_below_sibling(this._entry, this._footer);
        this._header.visible = !home;
        this._chart.visible = false;
        this._paintEntry();
        drawChrome(this);
        if (home && this._cache) {
            this._meetings = this._cache;
            this._stale = true;
            drawHome(this);
        }
        this._built = true;
        if (home && !this._meetings) this._list.add_child(dots(9, 'Fetching your conversations'));
        if (ready) this._list.add_child(label('Press Start when you are ready.', 'ok-empty'));
        else if (!home && this._meeting) this._drawMeeting();
        else if (!home) this._list.add_child(dots(9, 'Opening the conversation'));
        refresh(this);
        global.stage.set_key_focus(this._entry.clutter_text);
    }

    _error(text: string) {
        this._message.text = text;
        this._message.visible = !!text;
    }

    async _do(fn: () => Promise<unknown>) {
        try {
            this._error('');
            await fn();
        } catch (error) {
            const e = error as ClientError;
            if (!this._dead) this._error(e.message);
        }
    }

    // GNOME 45 has no vadjustment on the scroll view itself.
    _adjustment(): St.Adjustment {
        const scroll = this._scroll as unknown as LegacyScroll;
        return scroll.vadjustment ?? scroll.vscroll.adjustment;
    }

    // Lets a view module draw into the list and hand back what it changed.
    _withList(draw: (view: ListView) => boolean) {
        const view = {list: this._list, lines: this._lines, stamp: this._stamp};
        const changed = draw(view);
        this._stamp = view.stamp;
        return changed;
    }

    _drawMeeting() {
        const m = this._meeting;
        const adj = this._adjustment();
        const atEnd = adj.upper - adj.page_size - adj.value < 40;
        let changed = false;
        if (this._tab === 'transcript')
            changed = m ? this._withList(view => drawTranscript(view, m)) : false;
        else if (this._tab === 'ask') changed = drawAsk(this, m);
        else if (m) changed = this._withList(view => drawSummary(view, m, () => openMail(this, m)));
        // Follow new text, unless the reader has scrolled up.
        if (changed && atEnd && this._tab !== 'summary') {
            if (this._scrollTimer) GLib.source_remove(this._scrollTimer);
            this._scrollTimer = GLib.timeout_add(GLib.PRIORITY_DEFAULT, 60, () => {
                this._scrollTimer = 0;
                adj.value = adj.upper - adj.page_size;
                return GLib.SOURCE_REMOVE;
            });
        }
    }
}
