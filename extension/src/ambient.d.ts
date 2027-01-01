import '@girs/gjs';
import '@girs/gjs/dom';
import '@girs/gnome-shell/ambient';
import '@girs/gnome-shell/extensions/global';
import '@girs/soup-3.0';
declare module 'gi://Soup?version=3.0' {
    export {default} from '@girs/soup-3.0';
}
