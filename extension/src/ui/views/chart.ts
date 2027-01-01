import Clutter from 'gi://Clutter';
import GLib from 'gi://GLib';
import St from 'gi://St';
import type {Summary} from '../../types.js';
import {local} from '../../lib/format.js';
import {vbox} from '../widgets.js';

// Minutes recorded on each of the last fourteen days.
export function drawChart(chart: St.BoxLayout, meetings: Summary[]) {
    const now = GLib.DateTime.new_now_local();
    const days = Array.from({length: 14}, (_v, i) => ({
        key: now.add_days(i - 13)!.format('%F')!,
        count: 0,
        secs: 0,
    }));
    for (const m of meetings) {
        const key = local(m.started_at)?.format('%F');
        const day = days.find(d => d.key === key);
        if (day) {
            day.count++;
            day.secs += m.duration_sec ?? 0;
        }
    }
    const top = Math.max(60, ...days.map(d => d.secs));
    chart.destroy_all_children();
    const bars = new St.BoxLayout({style_class: 'ok-graph', x_expand: true, y_expand: false});
    days.forEach((day, i) => {
        const slot = vbox({y_expand: true});
        const bar = new St.Widget({
            style_class: `ok-graph-bar ${i === 13 ? 'ok-graph-today' : ''}`,
            x_align: Clutter.ActorAlign.CENTER,
            y_align: Clutter.ActorAlign.END,
            y_expand: true,
        });
        bar.height = day.count ? Math.max(8, Math.round((44 * day.secs) / top)) : 3;
        bar.opacity = day.count ? 255 : 70;
        slot.add_child(bar);
        bars.add_child(slot);
    });
    const today = days[13];
    chart.add_child(bars);
    chart.add_child(new St.Label({text: now.format('%a, %b %-d') ?? '', style_class: 'ok-day'}));
    chart.add_child(
        new St.Label({
            style_class: 'ok-muted',
            text: `${today.count} ${today.count === 1 ? 'meeting' : 'meetings'}, ${Math.round(today.secs / 60)} min today`,
        }),
    );
}
