package madhumakkhi

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/BurntSushi/toml"
)

// Config is the config file, written by people, never by the daemon:
//
//	[devices.office]
//	ieee = "60:83:da:ff:fe:23:b4:6a"
//	room = "office"
//
//	[boiler]
//	incomfort = "10.0.20.10"
//
//	[homekit]
//	pin = "12344321"
//	addr = "10.0.0.1:33140"
//	ifaces = ["br-lan"]
//
//	[http]
//	listen = "10.0.0.1:33141"
//	allow = ["10.0.0.15"]
//
//	[fan]
//	host = "10.0.20.19"
//	humidity = "bathroom-sensor"
//	reference = "hall-sensor"
//
// Devices are named by their key and found by their IEEE address. Room
// links devices: a sensor's temperature goes to the knobs in its room.
type Config struct {
	Devices map[string]*DeviceConfig `toml:"devices"`
	Boiler  BoilerConfig             `toml:"boiler"`
	HomeKit HomeKitConfig            `toml:"homekit"`
	HTTP    HTTPConfig               `toml:"http"`
	Fan     FanConfig                `toml:"fan"`

	byIEEE map[IEEE]*DeviceConfig
}

// BoilerConfig is the [boiler] section: how we make the boiler fire.
type BoilerConfig struct {
	InComfort string `toml:"incomfort"` // the LAN2RF gateway's address
	// The OpenTherm Gateway's address: if set, we steer the boiler's flow
	// temperature through it, and keep the thermostat at otgwFallback
	// through the LAN2RF.
	OTGW string `toml:"otgw"`
}

// DeviceConfig is one [devices.NAME] section.
type DeviceConfig struct {
	IEEE IEEE   `toml:"ieee"`
	Room string `toml:"room"`
	// For a switch: how HomeKit shows it: outlet (the default), light, or
	// none (not at all).
	HomeKit string `toml:"homekit"`

	name string
}

var nameRE = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// LoadConfig reads and checks the config file.
func LoadConfig(path string) (*Config, error) {
	var c Config
	md, err := toml.DecodeFile(path, &c)
	if err != nil {
		return nil, err
	}
	if und := md.Undecoded(); len(und) > 0 {
		return nil, fmt.Errorf("%s: unknown keys %v", path, und)
	}
	if err := c.index(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

func (c *Config) index() error {
	c.byIEEE = make(map[IEEE]*DeviceConfig)
	if p := c.HomeKit.Pin; p != "" && (len(p) != 8 || strings.Trim(p, "0123456789") != "") {
		return fmt.Errorf("homekit: pin %q: want eight digits", p)
	}
	if err := c.HTTP.check(); err != nil {
		return err
	}
	for name, d := range c.Devices {
		if !nameRE.MatchString(name) {
			return fmt.Errorf("device %q: names are lowercase letters, digits and dashes, starting with a letter", name)
		}
		switch d.HomeKit {
		case "", "outlet", "light", "none":
		default:
			return fmt.Errorf("device %q: homekit %q: want outlet, light or none", name, d.HomeKit)
		}
		if d.IEEE == 0 {
			return fmt.Errorf("device %q: no ieee", name)
		}
		if o, dup := c.byIEEE[d.IEEE]; dup {
			return fmt.Errorf("devices %q and %q have the same ieee %s", o.name, name, d.IEEE)
		}
		d.name = name
		c.byIEEE[d.IEEE] = d
	}
	return nil
}

// device returns the config of a device; c may be nil.
func (c *Config) device(ieee IEEE) (*DeviceConfig, bool) {
	if c == nil {
		return nil, false
	}
	d, ok := c.byIEEE[ieee]
	return d, ok
}
