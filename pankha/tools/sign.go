//go:build ignore

// Signs firmware for POST /ota with ML-DSA-44.
//
//	go run tools/sign.go -gen                          new key; writes main/ota.pub
//	go run tools/sign.go build/pankha.bin > signed.bin
//
// The key's seed lives in the Mac's keychain (pankha-ota-key).
// Output: signature | time (uint32, big endian) | image; time and image are signed.
package main

import (
	"crypto/mldsa"
	"encoding/binary"
	"encoding/hex"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"
)

func main() {
	log.SetFlags(0)
	if len(os.Args) != 2 {
		log.Fatal("usage: sign.go -gen | IMAGE")
	}
	if os.Args[1] == "-gen" {
		sk, err := mldsa.GenerateKey(mldsa.MLDSA44())
		check(err)
		// Without -U: refuses to replace an existing key
		check(exec.Command("security", "add-generic-password", "-a", "pankha",
			"-s", "pankha-ota-key", "-w", hex.EncodeToString(sk.Bytes())).Run())
		check(os.WriteFile("main/ota.pub", sk.PublicKey().Bytes(), 0o644))
		return
	}
	image, err := os.ReadFile(os.Args[1])
	check(err)
	out, err := exec.Command("security", "find-generic-password", "-s", "pankha-ota-key", "-w").Output()
	check(err)
	seed, err := hex.DecodeString(strings.TrimSpace(string(out)))
	check(err)
	sk, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), seed)
	check(err)
	msg := append(binary.BigEndian.AppendUint32(nil, uint32(time.Now().Unix())), image...)
	sig, err := sk.Sign(nil, msg, &mldsa.Options{Context: "pankha ota"})
	check(err)
	_, err = os.Stdout.Write(append(sig, msg...))
	check(err)
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
