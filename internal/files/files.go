package files

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Manager owns the file lifecycle: concurrency-safe creation, storage and closing of
// log files.
type Manager struct {
	mu sync.RWMutex

	files map[string]*os.File
}

// NewFileManager creates a FileManager with an initialized file map.
func NewFileManager() *Manager {
	return &Manager{
		files: make(map[string]*os.File),
	}
}

// add registers a file under the given path.
func (fm *Manager) add(path string, file *os.File) {
	fm.mu.Lock()
	defer fm.mu.Unlock()

	// Close the old file if one exists under this path
	if oldFile, exists := fm.files[path]; exists {
		oldFile.Close()
	}
	fm.files[path] = file
}

// delete removes the file of the given path from the manager.
func (fm *Manager) delete(path string) {
	fm.mu.Lock()
	defer fm.mu.Unlock()

	delete(fm.files, path)
}

// CreateLogFile creates a file and keeps it for a proper close later
func (fm *Manager) CreateLogFile(path, typeData string) (*os.File, error) {
	file, err := fm.prepareFile(path, typeData)
	if err != nil {
		return nil, err
	}

	filePath := file.Name()
	fm.add(filePath, file)

	// Add a timestamp when the file is opened (append mode only)
	if err := fm.writeStartMarker(file, filePath); err != nil {
		// On error close the file and drop it from the map
		fm.delete(filePath)
		file.Close()
		return nil, fmt.Errorf("failed to write start marker: %w", err)
	}

	return file, nil
}

// CloseAll closes every open log file
func (fm *Manager) CloseAll() error {
	fm.mu.Lock()
	defer fm.mu.Unlock()

	var errs []error
	for path, file := range fm.files {
		if err := file.Close(); err != nil {
			errs = append(errs, fmt.Errorf("failed to close %s: %w", path, err))
		}
		delete(fm.files, path)
	}

	if len(errs) > 0 {
		return fmt.Errorf("errors closing files: %v", errs)
	}

	return nil
}

// prepareFile readies the file for logging
func (fm *Manager) prepareFile(path, typeData string) (*os.File, error) {
	// Check whether the path exists
	fileInfo, err := os.Stat(path)
	if err == nil {
		if fileInfo.IsDir() {
			// A directory: create a timestamped file
			return fm.createTimestampFile(path, typeData)
		}

		// A file: open it for appending
		return os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	}

	if os.IsNotExist(err) {
		// The path does not exist: treat it as a file
		if isSimpleFileName(path) {
			// A plain file name: create it in the working directory
			return os.Create(path)
		}

		parentDir := filepath.Dir(path)
		if parentDir != "." {
			if info, statErr := os.Stat(parentDir); statErr != nil {
				if os.IsNotExist(statErr) {
					return nil, fmt.Errorf("parent directory does not exist: %s", parentDir)
				}

				return nil, fmt.Errorf("failed to stat parent directory %s: %w", parentDir, statErr)
			} else if !info.IsDir() {
				return nil, fmt.Errorf("parent path is not a directory: %s", parentDir)
			}
		}

		// A path with directories: try to create the file
		// Parent directories must exist
		return os.Create(path)
	}

	return nil, fmt.Errorf("failed to check path %s: %w", path, err)
}

// createTimestampFile creates a timestamped file in the given directory
func (fm *Manager) createTimestampFile(dir, typeData string) (*os.File, error) {
	timestamp := time.Now().Format("20060102-150405")

	name := timestamp + ".log"
	if typeData != "" {
		name = typeData + "-" + name
	}
	filename := filepath.Join(dir, name)

	return os.Create(filename)
}
