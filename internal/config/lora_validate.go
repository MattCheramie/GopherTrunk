package config

import "fmt"

// validateLoRa checks lora.channels: a bandwidth written in Hz, and
// spreading factors the decoder handles. (A 2.4 GHz bandwidth written
// rounded, "812 kHz" for 812.5, is corrected by the daemon with a startup
// warning rather than refused here.)
func (c Config) validateLoRa() []error {
	var errs []error
	for i, ch := range c.LoRa.Channels {
		path := fmt.Sprintf("lora.channels[%d]", i)
		if ch.Bandwidth != 0 && ch.Bandwidth < 1000 {
			errs = append(errs, fmt.Errorf("%s: bandwidth %d: the bandwidth is in Hz (125 kHz is 125000, 812.5 kHz is 812500)", path, ch.Bandwidth))
		}
		for j, sc := range ch.SubChannels {
			sf := sc.SpreadingFactor
			switch {
			case sf == 0, sf >= 7 && sf <= 12:
			case sf == 5 || sf == 6:
				errs = append(errs, fmt.Errorf("%s.sub_channels[%d]: spreading_factor %d: GopherTrunk decodes SF7 to SF12; SF5 and SF6 (SX126x, SX1280) are not decoded", path, j, sf))
			default:
				errs = append(errs, fmt.Errorf("%s.sub_channels[%d]: spreading_factor %d: want 7 to 12, or 0 to detect it", path, j, sf))
			}
		}
	}
	return errs
}
