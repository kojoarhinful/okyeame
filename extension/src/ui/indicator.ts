// Three bars beside the pointer while recording.
import Clutter from 'gi://Clutter';
import St from 'gi://St';
import * as Main from 'resource:///org/gnome/shell/ui/main.js';

const GAP = 26; // distance from the pointer, clear of the cursor image

export class Indicator {
    actor: St.BoxLayout;
    _bars: St.Widget[];
    _timeline: Clutter.Timeline;

    constructor() {
        this.actor = new St.BoxLayout({
            style_class: 'okyeame-bars',
            visible: false,
            reactive: false,
        });
        this._bars = [0, 1, 2].map(() => {
            const bar = new St.Widget({style_class: 'okyeame-bar'});
            bar.set_pivot_point(0.5, 0.5);
            this.actor.add_child(bar);
            return bar;
        });
        // Added straight to the shell's top layer. The chrome helpers take
        // different options on different GNOME versions, and a wrong one
        // stops the whole extension from starting.
        Main.layoutManager.uiGroup.add_child(this.actor);
        // A timeline ticks once per screen frame, so the bars move with the
        // pointer and not behind it.
        this._timeline = new Clutter.Timeline({
            actor: this.actor,
            duration: 1000,
            repeat_count: -1,
        });
        this._timeline.connect('new-frame', () => this._frame());
    }

    show(on: boolean) {
        if (on === this.actor.visible) return;
        this.actor.visible = on;
        if (on) {
            this.actor.get_parent()!.set_child_above_sibling(this.actor, null);
            this._frame();
            this._timeline.start();
        } else {
            this._timeline.stop();
        }
    }

    _frame() {
        const [x, y] = global.get_pointer();
        const [w, h] = this.actor.get_size();
        // Swap sides near the right and bottom edges.
        const left = x + GAP + w > global.stage.width ? x - GAP - w : x + GAP;
        const top = y + GAP + h > global.stage.height ? y - GAP - h : y + GAP;
        this.actor.translation_x = Math.round(left);
        this.actor.translation_y = Math.round(top);
        const t = Date.now() / 200;
        this._bars.forEach((bar, i) => (bar.scale_y = 0.35 + 0.65 * Math.abs(Math.sin(t + i))));
    }

    destroy() {
        this._timeline.stop();
        this.actor.destroy();
    }
}
