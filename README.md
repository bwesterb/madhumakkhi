madhumakkhi
===========

A small Zigbee coordinator daemon for TI Z-Stack sticks (such as the Sonoff
ZBDongle-P), written to control radiator knobs and read sensors at home.
It stays close to the wire: it passes the stick's messages through rather
than modelling devices.

    madhumakkhi daemon [-device /dev/zigbee] [-network file] [-v]   # owns the stick
    madhumakkhi status
    madhumakkhi znp 21 02                           # send an MT command
    madhumakkhi watch                               # every frame, both ways
    madhumakkhi devices                             # the device list

The daemon listens on a Unix socket (`/run/madhumakkhi/sock`, mode 0660)
with a small HTTP/JSON API, also usable with `curl --unix-socket`:

| Request          | Body / result                                                  |
|------------------|----------------------------------------------------------------|
| `GET /status`    | device, start time, stick firmware                             |
| `POST /znp`      | `{"cmd":"21 02","data":""}` → the SRSP, or `{}` for an AREQ    |
| `GET /events`    | stream of JSON lines, one per frame sent or received, decoded where understood |
| `GET /devices`   | the device list                                                |

`POST /znp` passes anything through, including writes to the stick's NV
memory: it can break the network. Every command is logged.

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
daemon never writes it, and reloads it on SIGHUP:

    [devices.office]
    ieee = "60:83:da:ff:fe:23:b4:6a"
    room = "office"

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

Packages
--------

- `znp`: the serial Monitor and Test protocol from TI SWRA198: frames,
  one synchronous request at a time, notifications.
- `zcl`: ZCL frame headers, data types, read records.
- `madhumakkhi`: the daemon, its API and a client.

Status
------

First iteration: talks to the stick. Next: forming or resuming the network,
joining devices, and sending and receiving ZCL frames.
