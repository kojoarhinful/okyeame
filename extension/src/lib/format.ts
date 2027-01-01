// Dates, titles and colours.
import GLib from 'gi://GLib';
import type {Summary} from '../types.js';

export const local = (iso: string) => GLib.DateTime.new_from_iso8601(iso, null)?.to_local();
export const isAutomatic = (title: string) =>
    /^Meeting \d{1,2} \w{3} \d{4}, \d\d:\d\d$/.test(title);
export const heading = (m: Summary) => (isAutomatic(m.title) ? when(m.started_at) : m.title);
export const clip = (text: string, n: number) =>
    text.length > n ? `${text.slice(0, n).trimEnd()}…` : text;

export function when(iso: string) {
    const d = local(iso);
    if (!d) return '';
    const today = GLib.DateTime.new_now_local().format('%F') === d.format('%F');
    return today ? `Today, ${d.format('%H:%M')}` : d.format('%-d %b, %H:%M');
}

// No red here: red means recording.
const RING_COLORS = ['#3b82f6', '#22a55b', '#f59e0b', '#8b5cf6', '#14b8a6', '#d946ef'];

// Each meeting keeps a colour from its id. Counting up from the oldest, a row
// that would match the one below it takes the next colour, also after a delete.
export function ringColors(items: Summary[]) {
    const colors: string[] = [];
    let below = -1;
    for (let i = items.length - 1; i >= 0; i--) {
        let n =
            [...items[i].id].reduce((h, c) => (h * 31 + c.charCodeAt(0)) >>> 0, 0) %
            RING_COLORS.length;
        if (n === below) n = (n + 1) % RING_COLORS.length;
        colors[i] = RING_COLORS[n];
        below = n;
    }
    return colors;
}
