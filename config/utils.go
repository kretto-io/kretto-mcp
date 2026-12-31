package conf

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// getEnvString returns a string from the environment or the default value
func getEnvString(key, defaultValue string) (string, error) {
	if value, exists := os.LookupEnv(key); exists {
		return strings.TrimSpace(value), nil
	}

	return defaultValue, nil
}

// getEnvBool returns a boolean from the environment or the default value
func getEnvBool(key string, defaultValue bool) (bool, error) {
	if value, exists := os.LookupEnv(key); exists {
		parsed, err := strconv.ParseBool(strings.TrimSpace(value))
		if err != nil {
			return defaultValue, fmt.Errorf("invalid boolean value for %s: %s", key, value)
		}

		return parsed, nil
	}

	return defaultValue, nil
}

// getEnvFloat64 returns a float from the environment or the default value
func getEnvFloat64(key string, defaultValue float64) (float64, error) {
	if value, exists := os.LookupEnv(key); exists {
		parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil {
			return defaultValue, fmt.Errorf("invalid float value for %s: %s", key, value)
		}

		return parsed, nil
	}

	return defaultValue, nil
}

// getEnvDuration returns a Go duration from the environment or the default value
func getEnvDuration(key string, defaultValue time.Duration) (time.Duration, error) {
	value, exists := os.LookupEnv(key)
	if !exists {
		return defaultValue, nil
	}

	parsed, err := time.ParseDuration(strings.TrimSpace(value))
	if err != nil {
		return defaultValue, fmt.Errorf("invalid duration value for %s: %s", key, value)
	}

	return parsed, nil
}
