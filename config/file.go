package conf

import (
	"os"
	"path/filepath"
	"strings"
)

// loadFromEnvFile adds env vars from a .env file placed next to the binary.
//
// A variable already present in the environment wins: a file value is only set when the variable
// is not there yet. A missing .env file is not an error. Nothing is written to stdout: under the
// stdio MCP transport stdout is reserved for the JSON-RPC protocol
func (cfg *Configuration) loadFromEnvFile() error {
	ex, err := os.Executable()
	if err != nil {
		return err
	}

	pathFileEnv := filepath.Join(filepath.Dir(ex), ".env")

	if _, err := os.Stat(pathFileEnv); err != nil {
		if os.IsNotExist(err) {
			return nil
		}

		return err
	}

	content, err := os.ReadFile(pathFileEnv)
	if err != nil {
		return err
	}

	for _, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(line)

		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}

		key := strings.TrimSpace(parts[0])
		value := strings.TrimSpace(parts[1])

		if _, found := os.LookupEnv(key); !found {
			if err := os.Setenv(key, value); err != nil {
				return err
			}
		}
	}

	return nil
}
