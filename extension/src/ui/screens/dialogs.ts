// Questions shown over the panel.
import Clutter from 'gi://Clutter';
import St from 'gi://St';
import type {Summary} from '../../types.js';
import {button, label, vbox} from '../widgets.js';
import type {Popup} from '../popup.js';
import {remove} from '../actions.js';

// A question shown over the panel. Refreshing pauses until it is answered.
export function openDialog(
    popup: Popup,
    title: string,
    text: string,
    field: St.Widget | null,
    yes: string,
    style: string,
    onYes: () => void,
    onCancel: () => void = () => popup._show('home'),
) {
    popup._hold = true;
    popup._built = false;
    popup._gen++;
    popup._busy = false;
    for (const child of popup.actor.get_children()) child.visible = child === popup._off;
    popup._off.destroy_all_children();
    const box = vbox({
        style_class: 'ok-splash-box',
        y_expand: true,
        y_align: Clutter.ActorAlign.CENTER,
    });
    box.add_child(label(title, 'ok-splash-title'));
    box.add_child(label(text, 'ok-splash-text'));
    if (field) box.add_child(field);
    const buttons = new St.BoxLayout({
        style_class: 'ok-footer',
        x_align: Clutter.ActorAlign.CENTER,
    });
    const cancel = button('Cancel', 'ok-pill ok-soft', onCancel);
    buttons.add_child(cancel);
    const accept = button(yes, `ok-pill ${style}`, onYes);
    buttons.add_child(accept);
    box.add_child(buttons);
    popup._off.add_child(box);
    popup._dialogFocus = (field as St.Entry | null)?.clutter_text ?? cancel;
    global.stage.set_key_focus(popup._dialogFocus);
    return accept;
}

export function confirmDelete(popup: Popup, m: Summary, about: string) {
    openDialog(
        popup,
        'Delete this conversation?',
        `"${about}" will be removed for good.`,
        null,
        'Delete',
        'ok-red',
        () => remove(popup, m.id),
    );
}
