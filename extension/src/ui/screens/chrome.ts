// Header, tabs and footer.
import Clutter from 'gi://Clutter';
import St from 'gi://St';
import {heading} from '../../lib/format.js';
import {button, iconButton, label, pill} from '../widgets.js';
import type {Popup} from '../popup.js';
import {quit} from '../screens/splash.js';
import {start, stop} from '../actions.js';

// Header, tabs and footer. Rebuilt only when what they show changes.
export function drawChrome(popup: Popup) {
    const s = popup._state,
        m = popup._meeting,
        id = popup._id;
    const live = !!s.recording && s.meeting === id;
    const saving = !!s.saving?.includes(id);
    const retry = s.unsaved === id && !!id;
    const stamp = JSON.stringify([
        popup._view,
        id,
        popup._tab,
        m?.title,
        m?.status,
        live,
        saving,
        retry,
        s.recording,
        s.meeting,
        popup._offline,
        popup._starting,
    ]);
    if (stamp === popup._chrome) return;
    popup._chrome = stamp;
    popup._header.destroy_all_children();
    popup._tabs.destroy_all_children();
    popup._footer.destroy_all_children();
    const home = popup._view === 'home';
    // Opened by Record: nothing is captured until Start is pressed.
    const ready = popup._view === 'ready';

    if (!home)
        popup._header.add_child(
            iconButton('go-previous-symbolic', 'All meetings', () => popup._show('home')),
        );
    const title = new St.Label({
        text: ready ? 'New recording' : m ? (heading(m) ?? '') : 'Meeting',
        style_class: 'ok-title',
        x_expand: true,
        y_align: Clutter.ActorAlign.CENTER,
    });
    popup._header.add_child(title);
    if (ready && !s.recording)
        popup._header.add_child(
            button(popup._starting ? 'Starting…' : 'Start', 'ok-pill ok-blue', () =>
                start(popup, popup._entry.text.trim()),
            ),
        );
    else if (live || retry)
        popup._header.add_child(
            button(live ? 'Stop' : 'Retry stop', 'ok-pill ok-red', () => stop(popup, id)),
        );
    else if (saving)
        popup._header.add_child(label('Saving…', 'ok-muted', {y_align: Clutter.ActorAlign.CENTER}));

    popup._tabs.visible = !home && !ready;
    if (!home && !ready) {
        const names = [
            ['transcript', 'Transcript'],
            ['ask', 'Ask'],
        ];
        if (m?.status === 'complete') names.push(['summary', 'Summary']);
        for (const [key, name] of names) {
            popup._tabs.add_child(
                button(
                    name,
                    key === popup._tab ? 'ok-tab ok-tab-on' : 'ok-tab',
                    () => {
                        popup._tab = key;
                        popup._stamp = '';
                        popup._list.destroy_all_children();
                        popup._lines = [];
                        popup._drawMeeting();
                        drawChrome(popup);
                    },
                    {x_expand: true},
                ),
            );
        }
    }

    popup._footer.add_child(
        pill('view-list-symbolic', 'Meetings', home ? 'ok-pill ok-soft' : 'ok-pill', () =>
            popup._show('home'),
        ),
    );
    if (s.recording) {
        if (s.meeting !== id)
            popup._footer.add_child(
                button('Recording now', 'ok-pill ok-red-text', () =>
                    popup._show('meeting', s.meeting),
                ),
            );
    } else if (!ready) {
        popup._footer.add_child(
            pill('list-add-symbolic', 'Record', 'ok-pill', () => popup._show('ready')),
        );
    }
    popup._footer.add_child(new St.Widget({x_expand: true}));
    popup._footer.add_child(
        iconButton('system-shutdown-symbolic', 'Quit Okyeame', () => quit(popup)),
    );
}
