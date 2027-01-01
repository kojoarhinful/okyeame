// Keeping the pop-up in step with the app.
import GLib from 'gi://GLib';
import type {Summary, AppState, Meeting} from '../types.js';
import type {ClientError} from '../lib/client.js';
import type {Popup} from './popup.js';
import {showSplash} from './screens/splash.js';
import {drawHome} from './screens/home.js';
import {drawChrome} from './screens/chrome.js';

export async function refresh(popup: Popup) {
    if (popup._busy || popup._dead || popup._bye || popup._hold) return;
    popup._busy = true;
    const gen = popup._gen;
    try {
        const state = await popup._client.call<AppState>('/local/state');
        if (gen !== popup._gen) return;
        const finished = (popup._state.saving?.length ?? 0) > (state.saving?.length ?? 0);
        popup._state = state;
        popup._offline = false;
        if (popup._mode === 'starting' && GLib.get_monotonic_time() - popup._startedAt < 3000000)
            return;
        if (popup._mode) {
            popup._clearWait();
            popup._show(state.meeting ? 'meeting' : 'home', state.meeting || '');
            return;
        }
        if (state.problem) popup._error(state.problem);
        else if (!state.has_token)
            popup._error(
                'Not set up yet. Run "okyeame setup SERVER TOKEN" in a terminal, then restart.',
            );
        if (popup._view === 'ready') {
            if (state.recording && !popup._starting) popup._show('meeting', state.meeting);
        } else if (popup._view === 'home') {
            if (!popup._meetings || finished || popup._stale) {
                const data = await popup._client.call<{meetings?: Summary[]}>('/api/meetings');
                if (gen !== popup._gen) return;
                popup._meetings = popup._cache = data.meetings ?? [];
                popup._saveList();
                popup._stale = false;
                prefetch(popup, popup._meetings!.slice(0, 10));
            }
            drawHome(popup);
        } else {
            const m = popup._meeting;
            const settled = m?.status === 'complete' && !state.saving?.includes(popup._id);
            if (!settled || finished || popup._stale) {
                const data = await popup._client.call<Meeting>(`/api/meetings/${popup._id}`);
                if (gen !== popup._gen) return;
                popup._meeting = data;
                popup._stale = false;
                popup._seen.set(data.id, data);
            }
            popup._drawMeeting();
        }
        drawChrome(popup);
    } catch (error) {
        const e = error as ClientError;
        if (gen !== popup._gen) return;
        popup._offline = !!e.offline;
        if (e.offline) {
            if (popup._mode !== 'starting' && popup._mode !== 'failed') showSplash(popup, 'off');
            return;
        }
        popup._error(e.message);
        drawChrome(popup);
    } finally {
        if (gen === popup._gen) popup._busy = false;
    }
}

// Fetch finished meetings ahead of time so they open at once.
export async function prefetch(popup: Popup, items: Summary[]) {
    for (const item of items) {
        if (popup._dead || item.status !== 'complete' || popup._seen.has(item.id)) continue;
        try {
            popup._seen.set(item.id, await popup._client.call<Meeting>(`/api/meetings/${item.id}`));
        } catch (_e) {
            return;
        }
    }
}
