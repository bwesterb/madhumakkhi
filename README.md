madhumakkhi
===========

> [!NOTE]
> :robot: Had Claude vibe a controller for our Zigbee smart radiator
> knobs (Sonoff), opentherm gateway, and switches. Works well for us,
> but your mileage may vary!

A small Zigbee coordinator daemon for TI Z-Stack sticks (such as the Sonoff
ZBDongle-P), with per-room heating on top:

- **Rooms.** Each room has a target temperature. A sensor's readings go into
  the external temperature of the radiator knobs (Sonoff TRVZB) in its room,
  and the knobs get the room's target. A TRVZB opens only about 1 °C below
  its setpoint, whatever its control precision says, so the daemon nudges a
  closed knob open 0.2 °C below the target: it raises the knob's setpoint
  until it opens, then puts it back. One that won't open is reported (weak
  batteries). A knob that lost its settings (new batteries) gets them back.
- **Boiler.** While a knob in a room below its target is open, the boiler
  heats. Through an [OpenTherm Gateway](https://otgw.tclcode.com/) the
  daemon chooses the flow temperature itself (40–75 °C): it follows the
  gateway's message stream and adapts to how the rooms warm and how the
  boiler burns, pausing after short burns. Rooms that are almost below their
  target take heat from the same burn. The room thermostat stays as the
  fallback. (Or, without an OTGW, it sets an InComfort thermostat through the
  LAN2RF gateway.)
- **Ventilation.** The fan speeds up while the bathroom is more humid than
  another room, through pankha, our ESP32 that speaks the fan's (Zehnder)
  radio protocol. A speed someone chooses, on the fan's remote, pankha's page
  or HomeKit, holds for an hour; then it's automatic again. Less than
  automatic asks is ignored.
- **HomeKit.** A bridge with a thermostat per room and the smart plugs
  (Sonoff S60ZBTPF) as outlets or lights, and the ventilation: off is
  automatic, on is high for an hour.
- **Monitoring.** A munin plugin for temperatures, knobs, batteries, link
  quality, plugs' power and the boiler; `mesh` shows the routing tables.

It stays close to the wire: it passes the stick's messages through rather
than modelling devices, and understands just the clusters these devices use.

    madhumakkhi daemon [-device /dev/zigbee] [-network file] [-config file] [-v]
    madhumakkhi status
    madhumakkhi znp 21 02                    # send an MT command
    madhumakkhi watch                        # every frame, both ways
    madhumakkhi devices                      # the devices and their latest values
    madhumakkhi rooms                        # rooms, and the boiler below them
    madhumakkhi set office 21.5              # a room's target; or off, on
    madhumakkhi switches                     # plugs: state, power, energy
    madhumakkhi on|off amplifier
    madhumakkhi fan [1-4|40%|auto]           # the ventilation, or set it for an hour
    madhumakkhi mesh [-graph]                # neighbour and routing tables
    madhumakkhi munin [config]               # munin multigraph plugin

The daemon listens on a Unix socket (`/run/madhumakkhi/sock`, mode 0660)
with a small HTTP/JSON API, also usable with `curl --unix-socket`:

| Request                 | Body / result                                                  |
|-------------------------|----------------------------------------------------------------|
| `GET /status`           | device, start time, stick firmware                             |
| `POST /znp`             | `{"cmd":"21 02","data":""}` → the SRSP, or `{}` for an AREQ    |
| `GET /events`           | stream of JSON lines, one per frame sent or received, decoded where understood |
| `GET /devices`          | the device list                                                |
| `GET /rooms`            | rooms: temperature, target, heating                            |
| `POST /rooms/NAME`      | `{"target": 21.5}`, `{"off": true}`                            |
| `GET /boiler`           | what the boiler does and why                                   |
| `GET /switches`         | plugs: state, power, energy                                    |
| `POST /switches/NAME`   | `{"on": true}`                                                 |
| `GET /fan`              | the ventilation: speed, someone's choice, what automatic asks and why |
| `POST /fan`             | `{"percent": 50}` for an hour, or `{"auto": true}`             |

`POST /znp` passes anything through, including writes to the stick's NV
memory: it can break the network. Every command is logged. To let a device
join: `madhumakkhi znp 25 36 0f fc ff fe 00` (254 s, on all routers).

What the daemon answers by itself
---------------------------------

- It registers endpoint 1 (Home Automation profile) on the stick, listing
  the Time cluster, again after the stick resets.
- Time (cluster 0x000a): Read Attributes from a device get a Read Attributes
  Response with the time, time zone and DST of the daemon's local zone, as
  Zigbee2MQTT computes them. `-time-epoch unix` (the default) counts from
  1970 as Sonoff devices expect; `-time-epoch zigbee` from 2000, the standard.
  Reads of other clusters get "unsupported attribute".
- Poll Control (cluster 0x0020): check-ins from sleepy devices get a
  check-in response (no fast polling: nothing is ever queued yet).
- Default Response to every other ZCL frame that asks for one.

Files
-----

With `-config`, a TOML file names devices and puts them in rooms; the
daemon never writes it, and reloads it on SIGHUP (a new HomeKit accessory
needs a restart):

    [boiler]
    otgw = "10.0.20.18"           # OpenTherm Gateway (OTGW firmware)
    # incomfort = "10.0.20.10"    # or: an InComfort LAN2RF gateway

    [homekit]
    pin = "12344321"

    [fan]
    host = "10.0.20.19"           # pankha
    humidity = "bathroom-sensor"  # speed up while this is more humid
    reference = "hall-sensor"     # than this

    [devices.office]
    ieee = "60:83:da:ff:fe:23:b4:6a"
    room = "office"

    [devices.xmas-lights]
    ieee = "a4:c1:38:2e:eb:c9:ff:ff"
    homekit = "light"             # or outlet (the default), none

When a device with a room reports its temperature (cluster 0x0402), the
daemon writes it into the external temperature of the radiator knobs
(Sonoff TRVZB) in that room, and switches them to use it.

With `-network`, the daemon keeps a network file (mode 0600): the network
(channel, PAN IDs, network key) and the devices it learned (IEEE address,
current short address, model). It checks that the stick runs that network,
starts it after a stick reset, adds devices that join and follows their
short addresses.

Next to it, `state.json` (or `-state`) holds what devices last reported,
saved every five minutes and on exit, so a restart doesn't start empty.
`rooms.json` (or `-rooms`) holds the rooms' targets, and `otgw.json` the
last flow temperature, so a heating period starts where the last one ended.

Packages
--------

- `pankha`: the firmware (C, ESP-IDF) of the ESP32 that controls the fan; see its
  README.
- `znp`: the serial Monitor and Test protocol from TI SWRA198: frames,
  one synchronous request at a time, notifications.
- `zcl`: ZCL frame headers, data types, read records.
- `madhumakkhi`: the daemon, its API and a client.
- `cmd/madhumakkhi`: the command.
