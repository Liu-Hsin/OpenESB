package admin

type AdminConfig struct {
	WebDir     string
	APIToken   string
	StrictSSRF bool
}

func (c AdminConfig) withDefaults() AdminConfig {
	if c.WebDir == "" {
		c.WebDir = "./web/dist"
	}
	if !c.StrictSSRF {
		c.StrictSSRF = true
	}
	return c
}
