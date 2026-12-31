package files

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// isSimpleFileName reports whether the path is a plain file name without separators
func isSimpleFileName(path string) bool {
	// An absolute path is not a plain file name
	if filepath.IsAbs(path) {
		return false
	}

	// Check for separators in relative paths
	return !strings.ContainsAny(path, `\/`)
}

func (fm *Manager) writeStartMarker(file *os.File, path string) error {
	fileInfo, err := os.Stat(path)
	if err != nil {
		return nil
	}

	// A non-empty existing file gets a separator first
	if fileInfo.Size() > 0 {
		marker := fmt.Sprintf("\n\n--- Program started at %s ---\n", time.Now().Format("2006-01-02 15:04:05.000"))

		// Write the marker
		if _, err := file.WriteString(marker); err != nil {
			return err
		}
	}

	return nil
}

// ValidatePath checks that the path of the intended file is valid
func ValidatePath(path string) error {
	if path == "" {
		return nil
	}

	// Check whether the path exists
	_, err := os.Stat(path)
	if err == nil {
		// The path exists: fine (a file or a directory)
		return nil
	}

	if os.IsNotExist(err) {
		// The path does not exist: check whether it can be created

		// Check whether the path is a plain file name (no separators)
		if isSimpleFileName(path) {
			// A plain name is created in the working directory
			return nil
		}

		// A path with directories: check that the parent exists
		parentDir := filepath.Dir(path)
		if parentDir == "." || parentDir == "/" {
			// A relative path in the current directory, or the root
			return nil
		}

		// Check that the directory exists
		if _, err := os.Stat(parentDir); err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("directory does not exist: %s", parentDir)
			}

			return fmt.Errorf("failed to check directory %s: %w", parentDir, err)
		}

		return nil
	}

	return fmt.Errorf("failed to check path %s: %w", path, err)
}

// ValidateFilePath checks that the file (config included) exists at the path
func ValidateFilePath(path string) error {
	if path == "" {
		return nil
	}

	// Check the given path
	if fileExists(path) {
		return nil
	}

	// A plain file name (no separators) is checked in the working directory
	if isSimpleFileName(path) {
		// Read the working directory
		wd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("failed to get working directory: %w", err)
		}

		fullPath := filepath.Join(wd, path)
		if fileExists(fullPath) {
			return nil
		}
	}

	return fmt.Errorf("file %s not found", path)
}

// ValidateDirPath checks that the path exists and is a directory
func ValidateDirPath(path string) error {
	if path == "" {
		return fmt.Errorf("path cannot be empty")
	}

	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("directory does not exist: %s", path)
		}

		return fmt.Errorf("error when check path %s: %w", path, err)
	}

	if !info.IsDir() {
		return fmt.Errorf("path %s exists, but not is directory", path)
	}

	return nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}

	return !info.IsDir()
}
