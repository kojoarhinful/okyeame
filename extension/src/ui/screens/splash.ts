// Full-panel screens, and turning Okyeame on and off.
import Clutter from 'gi://Clutter';
import GLib from 'gi://GLib';
import St from 'gi://St';
import type {ClientError} from '../../lib/client.js';
import {button, dots, label, vbox} from '../widgets.js';
import type {Popup} from '../popup.js';
import {refresh} from '../refresh.js';

export type SplashMode = 'off' | 'starting' | 'failed' | 'bye';

// The full-panel screens: off, starting, failed to start, goodbye.
export function showSplash(popup: Popup, mode: SplashMode) {
    for (const child of popup.actor.get_children()) child.visible = child === popup._off;
    popup._built = false;
    if (mode === popup._mode) return;
    popup._mode = mode;
    popup._off.destroy_all_children();
    const [title, text] = {
        off: [
            'Okyeame is here to help you with your conversations',
            'As your royal spokesperson, Okyeame listens, keeps the record, sums it up ' +
                'and answers for it when you ask.',
        ],
        starting: ['Waking Okyeame up', 'One moment.'],
        failed: ['Okyeame did not start', 'Run "okyeame" in a terminal to see why, or try again.'],
        bye: [
            'Okyeame is taking a little nap',
            'The palace is quiet for now. Your conversations are safe, ' +
                'and Okyeame will be here when you call. Thank you.',
        ],
    }[mode];
    const center = {x_align: Clutter.ActorAlign.CENTER};
    const box = vbox({
        style_class: 'ok-splash-box',
        y_expand: true,
        y_align: Clutter.ActorAlign.CENTER,
    });
    const badge = new St.Bin({
        style_class: 'ok-badge',
        ...center,
        child: new St.Icon({
            icon_size: 20,
            icon_name:
                mode === 'bye' ? 'weather-clear-night-symbolic' : 'audio-input-microphone-symbolic',
        }),
    });
    if (mode === 'bye') box.add_child(badge);
    if (mode === 'starting') box.add_child(dots(13));
    box.add_child(label(title, 'ok-splash-title'));
    box.add_child(label(text, 'ok-splash-text'));
    if (mode === 'off' || mode === 'failed') {
        const on = button('Turn Okyeame on', 'ok-pill ok-blue ok-big', () => launch(popup), center);
        box.add_child(on);
        global.stage.set_key_focus(on);
    }
    popup._off.add_child(box);
}

export function launch(popup: Popup) {
    const path =
        GLib.find_program_in_path('okyeame') ??
        GLib.build_filenamev([GLib.get_home_dir(), 'go', 'bin', 'okyeame']);
    showSplash(popup, 'starting');
    popup._startedAt = GLib.get_monotonic_time();
    popup._fast ||= GLib.timeout_add(GLib.PRIORITY_DEFAULT, 100, () => {
        if (popup._mode === 'starting') {
            refresh(popup);
            return GLib.SOURCE_CONTINUE;
        }
        popup._fast = 0;
        return GLib.SOURCE_REMOVE;
    });
    try {
        GLib.spawn_async(null, [path], null, GLib.SpawnFlags.DEFAULT, null);
        popup._later(10000, () => showSplash(popup, 'failed'));
    } catch (_e) {
        showSplash(popup, 'failed');
    }
}

export async function quit(popup: Popup) {
    popup._bye = true;
    popup._gen++;
    popup._busy = false;
    showSplash(popup, 'bye');
    try {
        await popup._client.call('/local/quit', {});
    } catch (error) {
        const e = error as ClientError;
        if (!e.offline) {
            popup._bye = false;
            popup._show('home');
            popup._error(e.message);
            return;
        }
    }
    if (popup._dead || !popup._bye) return;
    popup._offline = true;
    popup._state = {};
    popup.onStop?.();
    popup._later(3500, () => popup._menu.close());
}
