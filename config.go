package madhumakkhi

import (
	"fmt"
	"net/url"
	"regexp"

	"github.com/BurntSushi/toml"
)

// Config is the config file, written by people, never by the daemon:
//
//	[devices.office]
//	ieee = "60:83:da:ff:fe:23:b4:6a"
//	room = "office"
//
//	[setpoint]
//	follow = "http://10.25.0.6:8081/target"
//
// Devices are named by their key and found by their IEEE address. Room
// links devices: a sensor's temperature goes to the knobs in its room.
// Setpoint.Follow is a URL serving a temperature as a plain number, which
// all knobs get as their setpoint (see followSetpoint).
type Config struct {
	Devices  map[string]*DeviceConfig `toml:"devices"`
	Setpoint SetpointConfig           `toml:"setpoint"`

	byIEEE map[IEEE]*DeviceConfig
}

// SetpointConfig is the [setpoint] section.
type SetpointConfig struct {
	Follow string `toml:"follow"`
}

// DeviceConfig is one [devices.NAME] section.
type DeviceConfig struct {
	IEEE IEEE   `toml:"ieee"`
	Room string `toml:"room"`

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
	if f := c.Setpoint.Follow; f != "" {
		if u, err := url.Parse(f); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("setpoint: follow %q is not an http(s) URL", f)
		}
	}
	c.byIEEE = make(map[IEEE]*DeviceConfig)
	for name, d := range c.Devices {
		if !nameRE.MatchString(name) {
			return fmt.Errorf("device %q: names are lowercase letters, digits and dashes, starting with a letter", name)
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
