// The list of meetings.
import Clutter from 'gi://Clutter';
import St from 'gi://St';
import {clip, isAutomatic, ringColors, when} from '../../lib/format.js';
import {drawChart} from './chart.js';
import {iconButton, label, vbox} from '../widgets.js';
import type {Popup} from '../popup.js';
import {confirmDelete} from '../screens/dialogs.js';

export function drawHome(popup: Popup) {
    if (!popup._meetings) return;
    const query = popup._entry.text.trim().toLowerCase();
    const items = popup._meetings.filter(m =>
        `${m.title} ${m.preview ?? ''}`.toLowerCase().includes(query),
    );
    const stamp = JSON.stringify([query, items, popup._state.saving, popup._state.meeting]);
    if (stamp === popup._stamp) return;
    popup._stamp = stamp;
    drawChart(popup._chart, popup._meetings);
    popup._list.destroy_all_children();
    if (!items.length) {
        popup._list.add_child(
            label(
                query ? 'No meetings match.' : 'All quiet. Not even gossip. Press Record.',
                'ok-empty',
            ),
        );
    }
    const shown = items.slice(0, 40);
    const colors = ringColors(shown);
    for (const [i, m] of shown.entries()) {
        const live = popup._state.meeting === m.id;
        const busy = popup._state.saving?.includes(m.id) || m.status === 'processing';
        const row = new St.BoxLayout({
            style_class: 'ok-row-box',
            x_expand: true,
            x_align: Clutter.ActorAlign.FILL,
        });
        row.add_child(
            live
                ? new St.Widget({
                      y_align: Clutter.ActorAlign.START,
                      style_class: 'ok-mark ok-mark-live',
                  })
                : new St.Widget({
                      y_align: Clutter.ActorAlign.START,
                      style_class: 'ok-mark',
                      style: `border-color: ${colors[i]};`,
                  }),
        );
        const text = vbox();
        // An automatic title only repeats the time, so show what was said.
        const about = isAutomatic(m.title) && m.preview ? clip(m.preview, 70) : m.title;
        text.add_child(label(about, 'ok-row-title'));
        const note = live
            ? 'Recording'
            : busy
              ? 'Writing summary'
              : `${when(m.started_at)}, ${Math.max(1, Math.round((m.duration_sec ?? 0) / 60))} min`;
        text.add_child(new St.Label({text: note, style_class: 'ok-muted'}));
        row.add_child(text);
        const item = new St.Button({
            style_class: 'ok-row',
            child: row,
            x_expand: true,
            can_focus: true,
        });
        item.connect('clicked', () => popup._show('meeting', m.id));
        const line = new St.BoxLayout({
            style_class: 'ok-line',
            x_expand: true,
            reactive: true,
            track_hover: true,
        });
        line.add_child(item);
        const bin =
            live || busy
                ? null
                : iconButton('user-trash-symbolic', 'Delete conversation', () =>
                      confirmDelete(popup, m, about),
                  );
        const actors = [item];
        if (bin) {
            bin.add_style_class_name('ok-bin');
            bin.y_align = Clutter.ActorAlign.CENTER;
            bin.opacity = 0;
            line.add_child(bin);
            actors.push(bin);
        }
        const reveal = () => {
            const on =
                line.hover ||
                (actors as (Clutter.Actor | null)[]).includes(global.stage.get_key_focus());
            line[on ? 'add_style_class_name' : 'remove_style_class_name']('ok-line-on');
            if (bin) bin.opacity = on ? 255 : 0;
        };
        line.connect('notify::hover', reveal);
        for (const actor of actors) {
            actor.connect('key-focus-in', reveal);
            actor.connect('key-focus-out', reveal);
        }
        popup._list.add_child(line);
    }
    popup._chart.visible = true;
}
