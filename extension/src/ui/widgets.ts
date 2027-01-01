// Small building blocks shared by every screen.
import Clutter from 'gi://Clutter';
import Pango from 'gi://Pango';
import St from 'gi://St';

export const vbox = (params: Partial<St.BoxLayout.ConstructorProps> = {}) => {
    const box = new St.BoxLayout({x_expand: true, ...params});
    box.layout_manager.orientation = Clutter.Orientation.VERTICAL;
    return box;
};

export function label(
    text: string,
    style_class: string,
    params: Partial<St.Label.ConstructorProps> = {},
) {
    const l = new St.Label({text, style_class, ...params});
    l.clutter_text.line_wrap = true;
    l.clutter_text.line_wrap_mode = Pango.WrapMode.WORD_CHAR;
    l.clutter_text.ellipsize = Pango.EllipsizeMode.NONE;
    return l;
}

export function button(
    text: string | undefined,
    style_class: string,
    onClick: () => void,
    params: Partial<St.Button.ConstructorProps> = {},
) {
    const b = new St.Button({
        ...(text ? {label: text} : {}),
        style_class,
        can_focus: true,
        ...params,
    });
    b.connect('clicked', onClick);
    return b;
}

export const iconButton = (icon: string, name: string, onClick: () => void) =>
    button(undefined, 'ok-icon', onClick, {
        child: new St.Icon({icon_name: icon, icon_size: 16}),
        accessible_name: name,
    });

export function pill(icon: string, text: string, style_class: string, onClick: () => void) {
    const box = new St.BoxLayout({style_class: 'ok-pill-box'});
    box.add_child(new St.Icon({icon_name: icon, icon_size: 15}));
    box.add_child(new St.Label({text, y_align: Clutter.ActorAlign.CENTER}));
    return button(undefined, style_class, onClick, {child: box, accessible_name: text});
}

// Three dots that hop in turn, shown while something is on its way.
export function dots(size = 8, text = '') {
    const box = vbox({style_class: 'ok-wave-box'});
    const row = new St.BoxLayout({
        style_class: 'ok-wave',
        x_align: Clutter.ActorAlign.CENTER,
        height: size * 3,
    });
    const all = [0, 1, 2].map(() => {
        const dot = new St.Widget({
            width: size,
            height: size,
            y_align: Clutter.ActorAlign.CENTER,
            style: `background-color: #8a8a94; border-radius: ${size}px;`,
        });
        row.add_child(dot);
        return dot;
    });
    const timeline = new Clutter.Timeline({actor: row, duration: 1000, repeat_count: -1});
    timeline.connect('new-frame', () => {
        all.forEach((dot, i) => {
            const lift = Math.max(0, Math.sin(2 * Math.PI * (timeline.get_progress() - i * 0.15)));
            dot.translation_y = -size * 0.8 * lift;
            dot.opacity = 110 + Math.round(145 * lift);
        });
    });
    // Run only while on screen.
    row.connect('notify::mapped', () => (row.mapped ? timeline.start() : timeline.stop()));
    row.connect('destroy', () => timeline.stop());
    box.add_child(row);
    if (text) box.add_child(label(text, 'ok-splash-text'));
    return box;
}
