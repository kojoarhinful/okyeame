import Clutter from 'gi://Clutter';
import GLib from 'gi://GLib';
import St from 'gi://St';
import type {Meeting} from '../../types.js';
import {when} from '../../lib/format.js';
import {composeNotes} from '../../lib/notes.js';
import {button, label} from '../widgets.js';
import type {ListView} from './transcript.js';

export function copyButton(text: string, style: string, value: () => string) {
    let timer = 0;
    const b = button(
        text,
        style,
        () => {
            St.Clipboard.get_default().set_text(St.ClipboardType.CLIPBOARD, value() ?? '');
            b.label = 'Copied';
            b.add_style_class_name('ok-copied');
            if (timer) GLib.source_remove(timer);
            timer = GLib.timeout_add(GLib.PRIORITY_DEFAULT, 1500, () => {
                timer = 0;
                b.label = text;
                b.remove_style_class_name('ok-copied');
                return GLib.SOURCE_REMOVE;
            });
        },
        {x_align: Clutter.ActorAlign.START},
    );
    b.connect('destroy', () => {
        if (timer) GLib.source_remove(timer);
    });
    return b;
}

export function drawSummary(view: ListView, m: Meeting, onEmail: () => void) {
    const stamp = JSON.stringify([m.analysis, m.recap?.sent_at, m.recap?.send_count, m.warnings]);
    if (stamp === view.stamp) return false;
    view.stamp = stamp;
    view.list.destroy_all_children();
    const a = m.analysis ?? {};
    const section = (name: string, lines: string[]) => {
        if (!lines.length) return;
        view.list.add_child(label(name, 'ok-heading'));
        for (const line of lines) view.list.add_child(label(line, 'ok-text ok-turn'));
    };
    section('Summary', a.summary ? [a.summary] : []);
    section(
        'Decisions',
        (a.decisions ?? []).map(d => d.text + (d.status === 'confirmed' ? '' : ' (proposed)')),
    );
    section(
        'To do',
        (a.action_items ?? []).map(i => [i.task, i.owner, i.deadline].filter(x => x).join(', ')),
    );
    section('Open questions', a.unanswered_questions ?? []);
    section('Notes', m.warnings ?? []);
    view.list.add_child(
        copyButton('Copy summary', 'ok-chip', () => composeNotes(m, {summary: true, notes: true})),
    );
    view.list.add_child(
        button('Email this meeting', 'ok-pill ok-blue', onEmail, {
            x_align: Clutter.ActorAlign.START,
        }),
    );
    const recap = m.recap ?? {};
    const count = recap.send_count || (recap.sent_at ? 1 : 0);
    if (count) {
        view.list.add_child(
            label(
                `Emailed ${count === 1 ? 'once' : `${count} times`}. ` +
                    `Last to ${recap.sent_to}, ${when(recap.sent_at ?? '')}.`,
                'ok-muted ok-turn',
            ),
        );
    }
    return true;
}
