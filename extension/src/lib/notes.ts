// Turns a meeting into plain text for copying and email.
import type {Meeting} from '../types.js';

// The parts of a meeting that can be copied or emailed. Empty ones are left out.
export function meetingParts(m: Meeting): [key: string, name: string, text: string][] {
    const a = m.analysis ?? {};
    const block = (name: string, lines: string[]) =>
        lines.length ? `${name.toUpperCase()}\n\n${lines.join('\n')}` : '';
    const turns: {who: string; text: string}[] = [];
    for (const seg of m.segments ?? []) {
        const who = seg.speaker || 'Speaker';
        if (turns.at(-1)?.who === who) turns.at(-1)!.text += ` ${seg.text}`;
        else turns.push({who, text: seg.text});
    }
    const bullets = (name: string, items: string[]) =>
        items.length ? `${name}:\n${items.map(x => `- ${x}`).join('\n')}` : '';
    const notes = [
        bullets(
            'Decisions',
            (a.decisions ?? []).map(d => d.text + (d.status === 'confirmed' ? '' : ' (proposed)')),
        ),
        bullets(
            'To do',
            (a.action_items ?? []).map(i =>
                [i.task, i.owner, i.deadline].filter(x => x).join(', '),
            ),
        ),
        bullets('Still open', a.unanswered_questions ?? []),
        bullets('Heads up', m.warnings ?? []),
    ].filter(x => x);
    return [
        ['summary', 'Summary', block('Summary', a.summary ? [a.summary] : [])],
        [
            'notes',
            'Things to note',
            block('Things to note', notes.length ? [notes.join('\n\n')] : []),
        ],
        [
            'questions',
            'Follow-up questions',
            block(
                'Follow-up questions to Okyeame',
                (m.questions ?? []).map(
                    (q, i) =>
                        `${i + 1}. You asked: ${q.question_text}\nOkyeame answered: ${q.answer}\n`,
                ),
            ),
        ],
        [
            'transcript',
            'Transcript',
            block(
                'What was said',
                turns.map(t => `${t.who}: ${t.text}\n`),
            ),
        ],
    ];
}

export function composeNotes(m: Meeting, chosen: Record<string, boolean>) {
    return meetingParts(m)
        .filter(([key, , text]) => chosen[key] && text)
        .map(([, , text]) => text)
        .join('\n\n\n');
}
