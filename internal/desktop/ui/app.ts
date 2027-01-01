// The browser window used on desktops other than GNOME.
import type {ActionItem, AppState, Meeting, Summary} from '../../../extension/src/types.js';

// The link carries a one-time ticket, which is swapped for the real key.
const ticket = location.hash.slice(1);
history.replaceState(null, '', '/');
let key = sessionStorage.getItem('k') ?? '';
if (ticket) {
    const res = await fetch('/local/session', {method: 'POST', body: ticket});
    if (res.ok) {
        key = await res.text();
        sessionStorage.setItem('k', key);
    }
}
const $ = <T extends HTMLElement = HTMLElement>(id: string) => document.getElementById(id) as T;
const el = <K extends keyof HTMLElementTagNameMap>(tag: K, text?: string, cls?: string) => {
    const e = document.createElement(tag);
    if (text) e.textContent = text;
    if (cls) e.className = cls;
    return e;
};
async function api<T = unknown>(path: string, body?: object, method?: string): Promise<T> {
    const res = await fetch(path, {
        method: method || (body ? 'POST' : 'GET'),
        headers: {'X-Okyeame-Key': key, 'Content-Type': 'application/json'},
        body: body ? JSON.stringify(body) : null,
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw Error(data.error || res.statusText);
    return data;
}
const fail = (e: unknown) => {
    $('msg').textContent = (e as Error).message;
};
// A meeting in the list, or a search hit.
type Row = Partial<Summary> & {meeting_id?: string; snippet?: string; date?: string};
type View = 'home' | 'meeting' | 'settings';
let view: View = 'home';
let id = '';
let state: AppState = {};
let drawn = '';
let screen = 0;
function go(v: View, m?: string) {
    screen++;
    view = v;
    id = m || '';
    drawn = '';
    $('msg').textContent = '';
    $('main').textContent = '';
    $('foot').textContent = '';
    refresh();
}
$('back').onclick = () => go('home');
function action(text: string, cls = '', fn: () => Promise<unknown> = async () => {}) {
    const b = $<HTMLButtonElement>('act');
    b.disabled = false;
    b.hidden = !text;
    b.textContent = text;
    b.className = cls;
    b.onclick = async () => {
        b.disabled = true;
        try {
            await fn();
        } catch (e) {
            fail(e);
        }
        b.disabled = false;
    };
}

async function home() {
    const mine = screen;
    $('title').textContent = 'Okyeame';
    action('Start', 'main', async () => {
        await api('/local/start', {title: ''});
        state = await api<AppState>('/local/state');
        go('meeting', state.meeting);
    });
    const search = el('input');
    search.placeholder = 'Search meetings';
    const list = el('div');
    $('main').append(search, list);
    const rows = (items: Row[]) => {
        list.textContent = '';
        if (!items.length) list.append(el('p', 'Nothing here yet.', 'muted'));
        for (const m of items) {
            const r = el('div', '', 'row');
            r.append(
                el('div', m.title),
                el(
                    'small',
                    m.snippet ||
                        m.preview ||
                        new Date(m.started_at || m.date || '').toLocaleString(),
                ),
            );
            r.onclick = () => go('meeting', m.meeting_id || m.id);
            list.append(r);
        }
    };
    let timer: number | undefined;
    search.oninput = () => {
        clearTimeout(timer);
        timer = window.setTimeout(async () => {
            try {
                const q = search.value.trim();
                if (mine === screen)
                    rows(
                        q
                            ? (await api<{hits?: Row[]}>('/api/search?q=' + encodeURIComponent(q)))
                                  .hits || []
                            : (await api<{meetings?: Row[]}>('/api/meetings')).meetings || [],
                    );
            } catch (e) {
                fail(e);
            }
        }, 250);
    };
    const s = el('button', 'Settings');
    s.onclick = () => go('settings');
    $('foot').append(s);
    const first = await api<{meetings?: Summary[]}>('/api/meetings');
    if (mine === screen) rows(first.meetings || []);
}

function section(box: HTMLElement, name: string, lines: string[]) {
    if (!lines.length) return;
    box.append(el('h4', name));
    for (const l of lines) box.append(el('p', l));
}

async function meeting() {
    const mine = screen;
    const m = await api<Meeting>('/api/meetings/' + id);
    if (mine !== screen) return;
    const live = state.recording && state.meeting === id;
    $('title').textContent = m.title;
    const saving = (state.saving || []).includes(id);
    if (saving) action('');
    else if (live || state.unsaved === id)
        action(live ? 'Stop' : 'Retry stop', 'rec', async () => {
            await api('/local/stop', {id});
            go('meeting', id);
        });
    else if (m.status === 'failed')
        action('Summarise', 'main', async () => {
            await api('/api/meetings/' + id + '/stop', {});
            go('meeting', id);
        });
    else action('');
    const stamp = JSON.stringify([
        m.status,
        m.segments,
        m.interim,
        m.questions,
        m.recap?.sent_at,
        live,
        saving,
    ]);
    if (stamp === drawn) return;
    drawn = stamp;
    if (!$('foot').firstChild) {
        const input = el('input');
        input.placeholder = 'Ask about this meeting';
        input.onkeydown = async (e: KeyboardEvent) => {
            if (e.key !== 'Enter' || !input.value.trim()) return;
            const text = input.value;
            input.disabled = true;
            input.value = 'Thinking…';
            try {
                await api('/api/meetings/' + id + '/questions', {text});
                input.value = '';
                await meeting();
                $('main').scrollTop = 1e9;
            } catch (err) {
                input.value = text;
                fail(err);
            }
            input.disabled = false;
        };
        $('foot').append(input);
    }
    const box = $('main');
    const bottom = box.scrollHeight - box.scrollTop - box.clientHeight < 60;
    box.textContent = '';
    for (const w of m.warnings || []) box.append(el('small', w));
    if (saving) box.append(el('p', 'Writing your summary…', 'muted'));
    const a = m.analysis || {};
    if (m.status === 'complete') {
        const send = el(
            'button',
            m.recap?.sent_at ? 'Sent to ' + m.recap.sent_to : 'Send by email',
        );
        send.disabled = !!m.recap?.sent_at;
        send.onclick = () => email(m);
        box.append(send);
        section(box, 'SUMMARY', a.summary ? [a.summary] : []);
        section(
            box,
            'DECISIONS',
            (a.decisions || []).map(d => d.text + (d.status === 'confirmed' ? '' : ' (proposed)')),
        );
        section(
            box,
            'ACTIONS',
            (a.action_items || []).map(
                (i: ActionItem) =>
                    i.task +
                    (i.owner ? ' · ' + i.owner : '') +
                    (i.deadline ? ' · ' + i.deadline : ''),
            ),
        );
        section(box, 'OPEN QUESTIONS', a.unanswered_questions || []);
    }
    const lines = [...(m.segments || []), ...Object.values(m.interim || {})];
    section(
        box,
        'TRANSCRIPT',
        lines.map(s => (s.speaker || '…') + ': ' + s.text),
    );
    if (live && !lines.length) box.append(el('p', 'Listening…', 'muted'));
    for (const q of m.questions || []) box.append(el('p', q.question_text, 'q'), el('p', q.answer));
    if (live && bottom) box.scrollTop = 1e9;
}

function email(m: Meeting) {
    const d = $<HTMLDialogElement>('dlg');
    d.textContent = '';
    const to = el('input');
    to.type = 'email';
    to.placeholder = 'Email address';
    const body = el('textarea');
    body.rows = 9;
    body.value = m.recap?.body ?? '';
    const send = el('button', 'Send', 'main');
    const no = el('button', 'Cancel');
    const err = el('p', '', 'muted');
    no.onclick = () => d.close();
    send.onclick = async () => {
        send.disabled = true;
        try {
            await api('/api/meetings/' + m.id + '/recap/send', {
                to: to.value,
                subject: m.recap?.subject,
                body: body.value,
            });
            d.close();
            drawn = '';
            await meeting();
        } catch (e) {
            err.textContent = (e as Error).message;
            send.disabled = false;
        }
    };
    d.append(el('b', 'Send summary'), to, body, err, send, document.createTextNode(' '), no);
    d.showModal();
}

function settings() {
    $('title').textContent = 'Settings';
    action('');
    const server = el('input');
    server.value = state.server || '';
    const token = el('input');
    token.type = 'password';
    token.placeholder = state.has_token ? 'Token saved. Leave empty to keep it.' : 'Token';
    const save = el('button', 'Save', 'main');
    save.onclick = async () => {
        try {
            await api('/local/config', {server: server.value, token: token.value});
            state = await api<AppState>('/local/state');
            go('home');
        } catch (e) {
            fail(e);
        }
    };
    $('main').append(el('h4', 'SERVER'), server, el('h4', 'TOKEN'), token, el('h4', ' '), save);
}

async function refresh() {
    $('back').hidden = view === 'home';
    try {
        state = await api<AppState>('/local/state');
        if (state.problem) $('msg').textContent = state.problem;
        if (view === 'home') await home();
        else if (view === 'meeting') await meeting();
        else settings();
    } catch (e) {
        fail(e);
    }
}
let busy = false;
setInterval(async () => {
    if (view !== 'meeting' || busy) return;
    busy = true;
    try {
        state = await api<AppState>('/local/state');
        if (state.problem) $('msg').textContent = state.problem;
        await meeting();
    } catch (e) {
        fail(e);
    }
    busy = false;
}, 500);
addEventListener('keydown', e => {
    if (e.key === 'Escape' && !$<HTMLDialogElement>('dlg').open) window.close();
});
go('home');
