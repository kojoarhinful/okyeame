# Okyeame

Think of it as the chief's linguist, but for your meetings. Okyeame (Ɔkyeame) means the royal spokesperson in Akan, from Ghana, so this is a fun little twist on a very old job.

Okyeame is a personal meeting agent for Linux. It sits in your top bar, listens to you and your call at the same time, writes a live transcript, then gives you a summary, an email recap, and answers to your follow-up questions.

<p align="center">
  <img src="assets/s1.png" width="46%" alt="Okyeame meetings list" />
  <img src="assets/s2.png" width="46%" alt="Okyeame live transcript with speaker labels" />
</p>

## how to use

1. Put on headphones. Okyeame records your mic as `You` and your speaker output as everyone else.
2. Join the call in any app. Browser, Zoom, Discord, Sesame, whatever.
3. Start a meeting from the top bar.
4. Talk.

Multiple remote speakers get labeled `Person A`, `Person B` by Deepgram and are still a little experimental. Set `DEEPGRAM_API_KEY` on the Sprite for live streaming and those labels.

## getting started

### what you need

- Linux with PulseAudio or PipeWire
- Go 1.23+ and `pulseaudio-utils`
- Node.js 18+ for the GNOME extension
- GNOME for the top bar extension, or Chrome / Chromium on other desktops (this will not give you the better experience I get on GNOME)

### built with

- Go for the desktop app and server
- TypeScript for the GNOME extension and desktop window
- PulseAudio for capturing your mic and output monitor
- Fly.io Sprites for the server. It runs the meeting server in the cloud, so your laptop only records audio and shows the UI
- Deepgram for speech, streaming, and speaker diarization
- OpenRouter for summaries, recaps, and answers
- AgentMail for email recaps
- Box and Pinecone, optional, for archives and memory

### run it

```sh
cd okyeame
./install.sh
okyeame setup https://YOUR-SPRITE.sprites.app
okyeame
```

You get asked for the token, or pass it directly: `okyeame setup URL TOKEN`. After updating the GNOME extension, log out and back in.

<details>
<summary>server on a Sprite</summary>

```sh
GOOS=linux GOARCH=amd64 go build -o /tmp/okyeame ./cmd/okyeame
fly sprites file push /tmp/okyeame okyeame:/home/sprite/okyeame/okyeame
fly sprites exec -s okyeame -- sh -c 'cd /home/sprite/okyeame; pkill -x okyeame || true; chmod +x okyeame; set -a; . ./okyeame.env; set +a; setsid nohup ./okyeame server >>okyeame.log 2>&1 </dev/null &'
fly sprites config update okyeame --url-auth public
```

In `/home/sprite/okyeame/okyeame.env` set `PORT=8080`, `OKYEAME_TOKEN`, `OKYEAME_DATA_DIR`, `AGENTMAIL_INBOX`, and optionally `DEEPGRAM_API_KEY`. Only make it public when `OKYEAME_TOKEN` is set.

</details>

## help me

Yeah, if you find issues, kindly let me know how to help. You can make a PR too.

```sh
npm ci
npm run typecheck
npm run format:check
npm run build
go test ./cmd/... ./internal/...
```

---

This is a tool I would want on any OS I use. I'm using it as a daily thing now, and you should too. You'll love it :)
