# pankha (पंखा): controls the Zehnder ComfoFan

Our own firmware (C, ESP-IDF 6.1.1) for an ESP32 with an nRF905 radio, that acts
as an extra remote for the ventilation. madhumakkhi decides the speed; without it (it listens to
`/events?serf`) the fan goes back to low after two hours.

| nRF905 | VCC | GND | SCK | MOSI | MISO | CSN | CE | PWR | TXEN | CD | DR |
|---|---|---|---|---|---|---|---|---|---|---|---|
| ESP32 | 3V3 | GND | D18 | D23 | D19 | TX2 (17) | D27 | D26 | D25 | D33 | D32 |

DR is optional: with it the radio wakes us (`dr` in `/status`), without it we look
every 10 ms.

HTTP on 10.0.20.19 port 80, open to whoever can reach it. Browsers may only
send commands from its own page, by the names in `allowed()` in `main/main.c`:

- `GET /`: a page to control it.
- `GET /status`: speed, percent of full power, whether a timer runs, `age` (s since the fan
  last answered; it's asked every 30 s), `missed` polls, WiFi signal.
- `GET /events`: a stream with the same status as a line of JSON, at once, on every
  change, and at least every minute. `n` counts the changes, to tell which is newer: this
  line or the answer to a `POST /speed`. At most four listeners: a
  fifth replaces the oldest, but not serf.
- `POST /speed?speed=1..4&timer=MINUTES` or `?percent=20..100`: answers once the fan
  confirmed it, 500 if it doesn't. Presets: 1 30%, 2 50%, 3 90%, 4 100%. With a
  percentage the fan reports speed 0. After the timer it returns to the previous speed. The fan ignores preset 0.
- `POST /pair`: then switch the fan's power off for 10 s and back on (it accepts
  remotes for a minute). Gives up after 5 min.
- `GET /frames`: the last 48 radio frames.
- `POST /ota`: signed firmware. Rolls back if the new one doesn't get online.

Updates are signed with ML-DSA-44, as HTTP here is unencrypted: `go run tools/sign.go
build/pankha.bin > signed.bin` (key: keychain `pankha-ota-key`; public key
`main/ota.pub`). The signing time is signed too, and must be later than that of the
last update. Verified with the mldsa-native in ESP-IDF: 17 ms, 11 KB of flash. With
a new key (`sign.go -gen`), the first update has to go over USB.

Build with `idf.py build`. First flash: `provision.sh`, then `idf.py flash` and
`esptool write-flash 0x9000 nvs.bin`.

Protocol (reverse-engineered by eelcohn/ZehnderComfoair, details from
Sanderhuisman's and Awakatanka's ESPHome-Zehnder-RF): see `main/zehnder.c`. The fan
repeats each reply ~10 times in 250 ms, with byte 4 counting down the
milliseconds: wait for it to finish before the next question.
