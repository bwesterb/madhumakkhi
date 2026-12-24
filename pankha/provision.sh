#!/bin/bash
# Makes nvs.bin (WiFi, optionally the pairing) from the Mac's keychain.
# Usage, in an ESP-IDF shell: provision.sh DIR SSID [PAIRING]
# The password is the keychain item fan-esp-wifi. PAIRING, to keep one: hex of struct
# pairing (zehnder.h): network (4 bytes, little endian), us, fan, 0000. Anyone who has
# it can control the fan.
set -eu
umask 077
export W SSID="$2" PAIR="${3-}"
W="$(security find-generic-password -s fan-esp-wifi -w)"
trap 'rm -f "$1/nvs.csv"' EXIT
python3 - "$1/nvs.csv" <<'P'
import csv, os, sys, time
w = csv.writer(open(sys.argv[1], "w", newline=""))
w.writerows([["key", "type", "encoding", "value"], ["pankha", "namespace", "", ""],
             ["ssid", "data", "string", os.environ["SSID"]], ["psk", "data", "string", os.environ["W"]],
             ["signed", "data", "u32", int(time.time())]]) # older updates are refused
if os.environ["PAIR"]:
    w.writerow(["pairing", "data", "hex2bin", os.environ["PAIR"]])
P
python3 "$IDF_PATH/components/nvs_flash/nvs_partition_generator/nvs_partition_gen.py" \
    generate "$1/nvs.csv" "$1/nvs.bin" 0x4000
