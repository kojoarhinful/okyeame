// Sending a meeting by email.
import St from 'gi://St';
import type {Meeting} from '../../types.js';
import type {ClientError} from '../../lib/client.js';
import {isAutomatic, local} from '../../lib/format.js';
import {composeNotes, meetingParts} from '../../lib/notes.js';
import {button, label, vbox} from '../widgets.js';
import type {Popup} from '../popup.js';
import {openDialog} from '../screens/dialogs.js';

// Choose what to send, and to whom.
export function openMail(popup: Popup, m: Meeting) {
    const chosen: Record<string, boolean> = {};
    const form = vbox({style_class: 'ok-form'});
    for (const [key, name, text] of meetingParts(m)) {
        chosen[key] = !!text && (key === 'summary' || key === 'notes');
        const row = new St.BoxLayout({style_class: 'ok-pill-box', x_expand: true});
        const tick = new St.Icon({icon_name: 'object-select-symbolic', icon_size: 14});
        tick.opacity = chosen[key] ? 255 : 0;
        row.add_child(tick);
        row.add_child(new St.Label({text: text ? name : `${name} (nothing yet)`, x_expand: true}));
        const option = button(
            undefined,
            'ok-chip',
            () => {
                chosen[key] = !chosen[key];
                tick.opacity = chosen[key] ? 255 : 0;
            },
            {child: row, x_expand: true, accessible_name: name, reactive: !!text},
        );
        option.opacity = text ? 255 : 120;
        form.add_child(option);
    }
    const to = new St.Entry({style_class: 'ok-entry', x_expand: true, can_focus: true});
    const hint = new St.Label({text: 'Email address'});
    to.hint_actor = hint;
    to.text = popup._lastTo || m.recap?.sent_to || '';
    to.clutter_text.connect('key-focus-in', () => popup._paintEntry(to, hint));
    to.clutter_text.connect('key-focus-out', () => popup._paintEntry(to, hint));
    form.add_child(to);
    const problem = label('', 'ok-error', {visible: false});
    form.add_child(problem);
    const fail = (text: string) => {
        problem.text = text;
        problem.visible = true;
    };
    const back = () => popup._show('meeting', m.id);
    let sending = false;
    const send = openDialog(
        popup,
        'Send by email',
        'Pick what goes in.',
        form,
        'Send',
        'ok-blue',
        async () => {
            if (sending) return;
            const body = composeNotes(m, chosen);
            const address = to.text.trim();
            if (!body || !address)
                return fail(body ? 'Enter an email address.' : 'Pick at least one thing to send.');
            sending = true;
            send.label = 'Sending…';
            const name = isAutomatic(m.title)
                ? local(m.started_at)?.format('%a %-d %b, %H:%M')
                : m.title;
            let gone = false;
            send.connect('destroy', () => (gone = true));
            try {
                const updated = await popup._client.call<Meeting>(
                    `/api/meetings/${m.id}/recap/send`,
                    {
                        to: address,
                        subject: `Okyeame notes: ${name}`,
                        body:
                            `Here are your notes from the conversation on ${local(m.started_at)?.format('%A %-d %B at %H:%M')}.` +
                            `\n\n\n${body}\n\nSent from Okyeame.`,
                        resend: false,
                    },
                );
                popup._lastTo = address;
                popup._seen.set(m.id, updated);
                if (!gone && !popup._dead) back();
            } catch (error) {
                const e = error as ClientError;
                if (gone || popup._dead) return;
                sending = false;
                send.label = 'Send';
                fail(
                    e.message.includes('already sent')
                        ? 'Update the Okyeame server to send again.'
                        : e.message,
                );
            }
        },
        back,
    );
    popup._paintEntry(to, hint);
    popup._dialogFocus = to.clutter_text;
    global.stage.set_key_focus(popup._dialogFocus);
}
