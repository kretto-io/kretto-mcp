package files

import (
	"fmt"
	"os"
	"time"
)

const (
	// DefaultWatchInterval is the file change check period
	DefaultWatchInterval = 1 * time.Minute
)

// Fingerprint is a file fingerprint (mtime plus size)
type Fingerprint struct {
	ModTime time.Time
	Size    int64
	Exists  bool
}

// NewWatcher creates a watcher over a fixed set of files
func NewWatcher(paths []string, interval time.Duration, onChange func() error, onError func(error)) *Poller {
	if len(paths) == 0 {
		return NewPoller(nil, nil, interval, onChange, onError)
	}

	return NewPoller(func() ([]string, error) { return paths, nil }, nil, interval, onChange, onError)
}

// FingerprintsOf collects the file fingerprints
func FingerprintsOf(paths ...string) ([]Fingerprint, error) {
	fingerprints := make([]Fingerprint, 0, len(paths))

	for _, path := range paths {
		if path == "" {
			fingerprints = append(fingerprints, Fingerprint{})

			continue
		}

		info, err := os.Stat(path)
		if err != nil {
			if os.IsNotExist(err) {
				fingerprints = append(fingerprints, Fingerprint{})

				continue
			}

			return nil, fmt.Errorf("failed to stat %s: %w", path, err)
		}

		fingerprints = append(fingerprints, Fingerprint{
			ModTime: info.ModTime(),
			Size:    info.Size(),
			Exists:  true,
		})
	}

	return fingerprints, nil
}
