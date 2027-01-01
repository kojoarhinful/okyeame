// Talks to the running Okyeame app on this computer.
import Gio from 'gi://Gio';
import GLib from 'gi://GLib';
import Soup from 'gi://Soup?version=3.0';

const BASE = 'http://127.0.0.1:47615';
export const runtimePath = (name: string) =>
    GLib.build_filenamev([GLib.get_user_runtime_dir(), name]);

export type ClientError = Error & {offline?: boolean; status?: number};

const offline = (): ClientError =>
    Object.assign(new Error('Okyeame is not running.'), {offline: true});

export class Client {
    _session: Soup.Session;
    _cancel: Gio.Cancellable;
    _key: string;

    constructor() {
        this._session = new Soup.Session({timeout: 90});
        this._cancel = new Gio.Cancellable();
        this._key = '';
    }

    // The key changes each time the app starts.
    _readKey(): Promise<string> {
        return new Promise((resolve, reject) => {
            const address = new Gio.UnixSocketAddress({path: runtimePath('okyeame.sock')});
            new Gio.SocketClient().connect_async(address, this._cancel, (client, res) => {
                try {
                    const conn = client!.connect_finish(res);
                    conn.get_output_stream().write_all(new TextEncoder().encode('key\n'), null);
                    const input = new Gio.DataInputStream({base_stream: conn.get_input_stream()});
                    input.read_line_async(GLib.PRIORITY_DEFAULT, this._cancel, (stream, r) => {
                        try {
                            const [line] = stream!.read_line_finish_utf8(r);
                            conn.close(null);
                            resolve(line ?? '');
                        } catch (_e) {
                            conn.close(null);
                            reject(offline());
                        }
                    });
                } catch (_e) {
                    reject(offline());
                }
            });
        });
    }

    async call<T = unknown>(
        path: string,
        body?: object,
        retried = false,
        method = body ? 'POST' : 'GET',
    ): Promise<T> {
        this._key ||= await this._readKey();
        const msg = Soup.Message.new(method, BASE + path)!;
        msg.request_headers!.append('X-Okyeame-Key', this._key);
        if (body) {
            const bytes = new TextEncoder().encode(JSON.stringify(body));
            msg.set_request_body_from_bytes('application/json', new GLib.Bytes(bytes));
        }
        let bytes: GLib.Bytes;
        try {
            bytes = await new Promise<GLib.Bytes>((resolve, reject) => {
                this._session.send_and_read_async(
                    msg,
                    GLib.PRIORITY_DEFAULT,
                    this._cancel,
                    (s, res) => {
                        try {
                            resolve(s!.send_and_read_finish(res));
                        } catch (e) {
                            reject(e);
                        }
                    },
                );
            });
        } catch (_e) {
            this._key = '';
            throw offline();
        }
        const status = msg.get_status();
        if (status === 403 && !retried) {
            this._key = '';
            return this.call(path, body, true, method);
        }
        let data: {error?: string} = {};
        try {
            data = JSON.parse(new TextDecoder().decode(bytes.get_data()!));
        } catch (_e) {
            // Some replies have no body.
        }
        if (status >= 300)
            throw Object.assign(new Error(data.error || `Request failed (${status})`), {status});
        return data as T;
    }

    destroy() {
        this._cancel.cancel();
        this._session.abort();
    }
}
