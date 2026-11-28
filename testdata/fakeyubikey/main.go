// A stand-in for age-plugin-yubikey in tests: an X25519 key behind the plugin protocol that
// asks for the PIN 123456 before unwrapping. --identity prints $FAKE_YUBIKEY_IDENTITY.
package main

import (
	"errors"
	"fmt"
	"os"

	"filippo.io/age"
	"filippo.io/age/plugin"
)

type identity struct {
	p  *plugin.Plugin
	id *age.X25519Identity
}

func (i *identity) Unwrap(stanzas []*age.Stanza) ([]byte, error) {
	pin, err := i.p.RequestValue("Enter PIN for fake YubiKey", true)
	if err != nil {
		return nil, err
	}
	if pin != "123456" {
		return nil, errors.New("wrong PIN")
	}
	return i.id.Unwrap(stanzas)
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--identity" {
		fmt.Println(os.Getenv("FAKE_YUBIKEY_IDENTITY"))
		return
	}
	p, err := plugin.New("yubikey")
	if err != nil {
		panic(err)
	}
	p.HandleRecipient(func(data []byte) (age.Recipient, error) { return age.ParseX25519Recipient(string(data)) })
	p.HandleIdentity(func(data []byte) (age.Identity, error) {
		id, err := age.ParseX25519Identity(string(data))
		return &identity{p, id}, err
	})
	os.Exit(p.Main())
}
