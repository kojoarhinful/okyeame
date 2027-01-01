import St from 'gi://St';
import type {Meeting, Segment} from '../../types.js';
import {dots, label, vbox} from '../widgets.js';

export interface Line {
    box: St.BoxLayout;
    who: St.Label;
    text: St.Label;
}
export interface ListView {
    list: St.BoxLayout;
    lines: Line[];
    stamp: string;
}

// One paragraph per turn. Only changed paragraphs are touched.
export function drawTranscript(view: ListView, m: Meeting) {
    const turns: {speaker: string; text: string; partial: boolean}[] = [];
    const add = (seg: Segment, partial: boolean) => {
        const speaker = seg.speaker || 'Speaker';
        const last = turns.at(-1);
        if (last && last.speaker === speaker && last.text.length < 420) {
            last.text += ` ${seg.text}`;
            last.partial ||= partial;
        } else {
            turns.push({speaker, text: seg.text, partial});
        }
    };
    (m.segments ?? []).forEach(seg => add(seg, false));
    Object.values(m.interim ?? {}).forEach(seg => add(seg, true));
    const shown = turns.slice(-80);
    const stamp = JSON.stringify([shown, turns.length]);
    if (stamp === view.stamp) return false;
    view.stamp = stamp;
    if (!shown.length) {
        view.list.destroy_all_children();
        view.lines = [];
        view.list.add_child(
            m.status === 'recording'
                ? dots(9, 'Listening…')
                : label('Nothing was heard.', 'ok-empty'),
        );
        return true;
    }
    if (!view.lines.length) view.list.destroy_all_children();
    while (view.lines.length > shown.length) view.lines.pop()!.box.destroy();
    shown.forEach((turn, i) => {
        let line = view.lines[i];
        if (!line) {
            line = {
                box: vbox({style_class: 'ok-turn'}),
                who: new St.Label(),
                text: label('', 'ok-text'),
            };
            line.box.add_child(line.who);
            line.box.add_child(line.text);
            view.list.add_child(line.box);
            view.lines.push(line);
        }
        line.who.style_class = turn.speaker === 'You' ? 'ok-who ok-who-you' : 'ok-who';
        line.who.text = turn.speaker;
        line.who.visible = i === 0 || shown[i - 1].speaker !== turn.speaker;
        line.text.text = turn.text;
        line.text.opacity = turn.partial ? 150 : 255;
    });
    return true;
}
