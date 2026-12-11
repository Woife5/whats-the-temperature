package store

import "math"

// AbsoluteHumidity returns the water vapour density in g/m³ for a temperature in °C
// and a relative humidity in %, using the Magnus formula. Nil in, nil out.
func AbsoluteHumidity(temperature float64, humidity *float64) *float64 {
	if humidity == nil {
		return nil
	}
	saturation := 6.112 * math.Exp(17.67*temperature/(temperature+243.5)) // hPa
	ah := saturation * *humidity * 2.1674 / (273.15 + temperature)
	ah = math.Round(ah*100) / 100
	return &ah
}
