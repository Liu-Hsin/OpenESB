package admin

type AdminConfig struct {
	WebDir        string
	APIToken      string
	StrictSSRF    bool
	StrictSSRFSet bool
	DisableStatic bool
}

func (c AdminConfig) withDefaults() AdminConfig {
	if c.WebDir == "" {
		c.WebDir = "./web/dist"
	}
	if !c.StrictSSRFSet {
		c.StrictSSRF = true
	}
	return c
}
