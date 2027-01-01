// Asking about a meeting.
import Clutter from 'gi://Clutter';
import GLib from 'gi://GLib';
import St from 'gi://St';
import type {Meeting, Question} from '../../types.js';
import type {ClientError} from '../../lib/client.js';
import {copyButton} from './summary.js';
import {dots, label, vbox} from '../widgets.js';
import type {Popup} from '../popup.js';
import {drawChrome} from '../screens/chrome.js';
import {start} from '../actions.js';

export function submit(popup: Popup) {
    const text = popup._entry.text.trim();
    if (popup._view === 'ready') {
        start(popup, text);
        return;
    }
    if (!text || popup._view !== 'meeting' || popup._pending) return;
    ask(popup, text);
}

export async function ask(popup: Popup, text: string) {
    const id = popup._id;
    popup._entry.text = '';
    popup._pending = text;
    popup._before = new Set((popup._meeting?.questions ?? []).map(q => q.id));
    popup._tab = 'ask';
    popup._stamp = '';
    popup._list.destroy_all_children();
    popup._drawMeeting();
    drawChrome(popup);
    try {
        const res = await popup._client.call<{question: Question}>(
            `/api/meetings/${id}/questions`,
            {text},
        );
        if (popup._id !== id || popup._dead) return;
        popup._typing = res.question.id;
        const m = popup._meeting;
        if (m && !m.questions?.some(q => q.id === res.question.id))
            m.questions = [...(m.questions ?? []), res.question];
    } catch (error) {
        const e = error as ClientError;
        if (popup._id !== id || popup._dead) return;
        popup._entry.text = text;
        popup._error(e.message);
    }
    popup._pending = '';
    popup._drawMeeting();
}

export function drawAsk(popup: Popup, m: Meeting | null): boolean {
    // While waiting, the new answer is not shown until it can be typed out.
    const questions = (m?.questions ?? []).filter(q => !popup._pending || popup._before?.has(q.id));
    const stamp = JSON.stringify([questions.map(q => q.id), popup._pending]);
    if (stamp === popup._stamp) return false;
    popup._stamp = stamp;
    popup._list.destroy_all_children();
    const bubble = (text: string) =>
        popup._list.add_child(label(text, 'ok-question', {x_align: Clutter.ActorAlign.END}));
    for (const q of questions) {
        bubble(q.question_text);
        const answer = label(q.answer, 'ok-answer');
        popup._list.add_child(answer);
        if (q.id === popup._typing) typeOut(popup, answer, q.answer);
        popup._list.add_child(copyButton('Copy answer', 'ok-link', () => q.answer));
    }
    if (popup._pending) {
        bubble(popup._pending);
        popup._list.add_child(dots(8));
    } else if (!questions.length) {
        const hello = vbox({style_class: 'ok-splash-box'});
        hello.add_child(label('Ask Okyeame', 'ok-splash-title'));
        hello.add_child(
            label(
                'Type below. The answer comes from what was said in this conversation.',
                'ok-splash-text',
            ),
        );
        popup._list.add_child(hello);
    }
    return true;
}

// The answer arrives word by word.
export function typeOut(popup: Popup, target: St.Label, text: string) {
    const words = text.split(' ');
    const step = Math.max(1, Math.ceil(words.length / 90));
    let shown = 0;
    target.text = '';
    let timer = GLib.timeout_add(GLib.PRIORITY_DEFAULT, 35, () => {
        shown += step;
        const done = shown >= words.length;
        target.text = done ? text : words.slice(0, shown).join(' ');
        const adj = popup._adjustment();
        adj.value = adj.upper - adj.page_size;
        if (!done) return GLib.SOURCE_CONTINUE;
        popup._typing = timer = 0;
        return GLib.SOURCE_REMOVE;
    });
    target.connect('destroy', () => {
        if (timer) GLib.source_remove(timer);
    });
}
