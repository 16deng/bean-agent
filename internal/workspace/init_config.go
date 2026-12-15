package workspace

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

func decodeInitConfig(data []byte, config *Config) error {
	// Keep the usual shape, type and single-value checks. The typed decoder
	// alone silently replaces or merges repeated fields.
	if err := decode(data, config); err != nil {
		return err
	}
	return checkConfigKeys(json.NewDecoder(bytes.NewReader(data)), data, false)
}

// Only the agents and checks maps have case-sensitive keys. Config, Agent
// and Check fields use encoding/json's case-insensitive matching.
func checkConfigKeys(dec *json.Decoder, data []byte, namedMap bool) error {
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') {
		return err // The typed decoder also allows null.
	}
	seen := make(map[string]int64)
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return err
		}
		name := token.(string)
		if !namedMap {
			for field := range seen {
				if strings.EqualFold(name, field) {
					name = field
					break
				}
			}
		}
		if first, ok := seen[name]; ok {
			location := func(end int64) string {
				line := 1 + bytes.Count(data[:end], []byte{'\n'})
				return fmt.Sprintf("byte %d (line %d)", end, line)
			}
			return fmt.Errorf("duplicate field ending at %s, first at %s. Keep only one occurrence", location(dec.InputOffset()), location(first))
		}
		seen[name] = dec.InputOffset()
		if namedMap || strings.EqualFold(name, "agents") || strings.EqualFold(name, "checks") {
			err = checkConfigKeys(dec, data, !namedMap)
		} else {
			err = dec.Decode(new(json.RawMessage))
		}
		if err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}
