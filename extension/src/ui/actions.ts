// Things the user does to a meeting.
import type {AppState} from '../types.js';
import type {ClientError} from '../lib/client.js';
import type {Popup} from './popup.js';
import {drawChrome} from './screens/chrome.js';

export async function start(popup: Popup, title = '') {
    if (popup._starting) return;
    popup._starting = true;
    drawChrome(popup);
    await popup._do(async () => {
        await popup._client.call('/local/start', {title});
        const state = await popup._client.call<AppState>('/local/state');
        popup._state = state;
        popup._starting = false;
        popup._show('meeting', state.meeting);
    });
    popup._starting = false;
    drawChrome(popup);
}

export function stop(popup: Popup, id: string) {
    // Change the screen first. The app saves in the background.
    popup._state = {
        ...popup._state,
        recording: false,
        meeting: '',
        unsaved: '',
        saving: [...(popup._state.saving ?? []), id],
    };
    popup.onStop?.();
    drawChrome(popup);
    popup._do(() => popup._client.call('/local/stop', {id}));
}

export async function remove(popup: Popup, id: string) {
    let problem = '';
    try {
        await popup._client.call(`/api/meetings/${id}`, undefined, false, 'DELETE');
        popup._cache = popup._cache?.filter(m => m.id !== id) ?? null;
        popup._seen.delete(id);
        popup._saveList();
    } catch (error) {
        const e = error as ClientError;
        problem =
            e.status === 405 ? 'Update the Okyeame server to delete conversations.' : e.message;
    }
    if (popup._dead || !popup._hold) return;
    popup._show('home');
    popup._error(problem);
}
