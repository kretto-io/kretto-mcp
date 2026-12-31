package files

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestFiles_NewFileManager checks creating the file manager and initializing the map
func TestFiles_NewFileManager(t *testing.T) {
	fm := NewFileManager()
	if fm == nil {
		t.Fatal("NewFileManager returned nil")
	}

	if fm.files == nil {
		t.Fatal("files map is nil")
	}

	if len(fm.files) != 0 {
		t.Errorf("expected empty map, got %d items", len(fm.files))
	}
}

// TestFileManager_AddAndDelete checks adding and deleting files in the manager
func TestFileManager_AddAndDelete(t *testing.T) {
	fm := NewFileManager()

	// Use t.TempDir() for automatic cleanup
	tmpDir := t.TempDir()
	tmpPath := filepath.Join(tmpDir, "test.log")

	tmpFile, err := os.Create(tmpPath)
	if err != nil {
		t.Fatal(err)
	}
	defer tmpFile.Close()

	// Test Add
	fm.add(tmpPath, tmpFile)
	if len(fm.files) != 1 {
		t.Errorf("expected 1 file, got %d", len(fm.files))
	}

	if _, exists := fm.files[tmpPath]; !exists {
		t.Error("file not found in map after Add")
	}

	// Test Delete
	fm.delete(tmpPath)
	if len(fm.files) != 0 {
		t.Errorf("expected 0 files after delete, got %d", len(fm.files))
	}
}

// TestFileManager_CreateLogFile checks creating log files in different scenarios
func TestFileManager_CreateLogFile(t *testing.T) {
	tests := []struct {
		name     string
		path     string
		typeData string
		wantErr  bool
	}{
		{
			name:     "simple file name",
			path:     "test.log",
			typeData: "",
			wantErr:  false,
		},
		{
			name:     "file with type prefix",
			path:     "trace.log",
			typeData: "trace",
			wantErr:  false,
		},
		{
			name:     "file in subdirectory",
			path:     "logs/app.log",
			typeData: "",
			wantErr:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create a temporary directory and change into it
			tmpDir := t.TempDir()
			originalWd, _ := os.Getwd()
			defer os.Chdir(originalWd)
			os.Chdir(tmpDir)

			// Create the required subdirectories
			if dir := filepath.Dir(tt.path); dir != "." {
				os.MkdirAll(dir, 0755)
			}

			fm := NewFileManager()
			file, err := fm.CreateLogFile(tt.path, tt.typeData)

			if tt.wantErr {
				if err == nil {
					t.Error("expected error, got nil")
				}
				return
			}

			if err != nil {
				t.Errorf("unexpected error: %v", err)
				return
			}
			defer func() {
				file.Close()
				fm.delete(file.Name())
			}()

			// Check that the file is created
			if _, err := os.Stat(tt.path); err != nil {
				t.Errorf("file not created: %v", err)
			}

			// Check that the file is added to the manager
			fm.mu.RLock()
			_, exists := fm.files[file.Name()]
			fm.mu.RUnlock()

			if !exists {
				t.Error("file not found in FileManager")
			}
		})
	}
}

// TestFileManager_CreateLogFile_AppendMarker checks appending the start marker to an existing file
func TestFileManager_CreateLogFile_AppendMarker(t *testing.T) {
	tmpDir := t.TempDir()
	tmpPath := filepath.Join(tmpDir, "test.log")

	// Create a file with existing content
	initialContent := "Existing log content\n"
	err := os.WriteFile(tmpPath, []byte(initialContent), 0644)
	if err != nil {
		t.Fatal(err)
	}

	fm := NewFileManager()
	file, err := fm.CreateLogFile(tmpPath, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		file.Close()
		fm.delete(file.Name())
	}()

	// Read the file content
	content, err := os.ReadFile(tmpPath)
	if err != nil {
		t.Fatal(err)
	}

	contentStr := string(content)
	if !strings.Contains(contentStr, "--- Program started at") {
		t.Error("start marker not found in file")
	}

	if !strings.Contains(contentStr, initialContent) {
		t.Error("initial content lost")
	}
}

// TestFileManager_CloseAll checks closing all open files
func TestFileManager_CloseAll(t *testing.T) {
	fm := NewFileManager()
	tmpDir := t.TempDir()

	// Create several temporary files
	files := make([]*os.File, 3)
	paths := make([]string, 3)

	for i := 0; i < 3; i++ {
		path := filepath.Join(tmpDir, "test", "file", string(rune('a'+i)), "test.log")
		os.MkdirAll(filepath.Dir(path), 0755)

		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		files[i] = file
		paths[i] = path
		fm.add(path, file)
	}

	// Close all files
	err := fm.CloseAll()
	if err != nil {
		t.Errorf("CloseAll returned error: %v", err)
	}

	// Check that all files are removed from the map
	fm.mu.RLock()
	defer fm.mu.RUnlock()

	if len(fm.files) != 0 {
		t.Errorf("expected empty map after CloseAll, got %d items", len(fm.files))
	}

	// Try to write to a closed file (must be an error)
	for _, file := range files {
		_, err := file.WriteString("test")
		if err == nil {
			t.Error("file should be closed")
		}
	}
}

// TestValidatePath checks path validation for log files
func TestValidatePath(t *testing.T) {
	tmpDir := t.TempDir()

	tests := []struct {
		name    string
		path    string
		setup   func()
		wantErr bool
	}{
		{
			name:    "empty path",
			path:    "",
			setup:   func() {},
			wantErr: false,
		},
		{
			name:    "simple file name",
			path:    "test.log",
			setup:   func() {},
			wantErr: false,
		},
		{
			name:    "existing file",
			path:    filepath.Join(tmpDir, "existing.log"),
			setup:   func() { os.WriteFile(filepath.Join(tmpDir, "existing.log"), []byte{}, 0644) },
			wantErr: false,
		},
		{
			name:    "existing directory",
			path:    filepath.Join(tmpDir, "logdir"),
			setup:   func() { os.MkdirAll(filepath.Join(tmpDir, "logdir"), 0755) },
			wantErr: false,
		},
		{
			name:    "path with existing parent dir",
			path:    filepath.Join(tmpDir, "parent", "test.log"),
			setup:   func() { os.MkdirAll(filepath.Join(tmpDir, "parent"), 0755) },
			wantErr: false,
		},
		{
			name:    "path with non-existent parent dir",
			path:    filepath.Join(tmpDir, "nonexistent", "test.log"),
			setup:   func() {},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.setup()
			err := ValidatePath(tt.path)
			if tt.wantErr && err == nil {
				t.Error("expected error, got nil")
			}
			if !tt.wantErr && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
}

// TestValidateConfigPath checks path validation for config files
func TestValidateConfigPath(t *testing.T) {
	tmpDir := t.TempDir()

	tests := []struct {
		name    string
		path    string
		setup   func()
		wantErr bool
	}{
		{
			name:    "empty path",
			path:    "",
			setup:   func() {},
			wantErr: false,
		},
		{
			name:    "existing file",
			path:    filepath.Join(tmpDir, "config.yaml"),
			setup:   func() { os.WriteFile(filepath.Join(tmpDir, "config.yaml"), []byte{}, 0644) },
			wantErr: false,
		},
		{
			name:    "non-existent file",
			path:    filepath.Join(tmpDir, "nonexistent.yaml"),
			setup:   func() {},
			wantErr: true,
		},
		{
			name:    "directory instead of file",
			path:    filepath.Join(tmpDir, "configdir"),
			setup:   func() { os.MkdirAll(filepath.Join(tmpDir, "configdir"), 0755) },
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.setup()
			err := ValidateFilePath(tt.path)
			if tt.wantErr && err == nil {
				t.Error("expected error, got nil")
			}
			if !tt.wantErr && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
}

// TestValidateDirPath checks path validation for directories
func TestValidateDirPath(t *testing.T) {
	tmpDir := t.TempDir()

	tests := []struct {
		name    string
		path    string
		setup   func()
		wantErr bool
	}{
		{
			name:    "empth path",
			path:    "",
			setup:   func() {},
			wantErr: true,
		},
		{
			name:    "existing directory",
			path:    tmpDir,
			setup:   func() {},
			wantErr: false,
		},
		{
			name: "file instead of directory",
			path: filepath.Join(tmpDir, "file.txt"),
			setup: func() {
				os.WriteFile(filepath.Join(tmpDir, "file.txt"), []byte{}, 0644)
			},
			wantErr: true,
		},
		{
			name:    "non-existent path",
			path:    filepath.Join(tmpDir, "nonexistent"),
			setup:   func() {},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.setup()
			err := ValidateDirPath(tt.path)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// TestIsSimpleFileName checks simple file name detection
func TestIsSimpleFileName(t *testing.T) {
	tests := []struct {
		name     string
		path     string
		expected bool
	}{
		{"simple file", "file.log", true},
		{"with dot", "file.tar.gz", true},
		{"relative path with slash", "dir/file.log", false},
		{"relative path with backslash", "dir\\file.log", false},
		{"absolute path", "/home/user/file.log", false},
		{"windows absolute", "C:\\Users\\file.log", false},
		{"empty", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isSimpleFileName(tt.path)
			if result != tt.expected {
				t.Errorf("isSimpleFileName(%q) = %v, expected %v", tt.path, result, tt.expected)
			}
		})
	}
}

// TestFileManager_CreateLogFile_Directory checks creating and storing the file
func TestFileManager_CreateLogFile_Directory(t *testing.T) {
	tmpDir := t.TempDir()
	originalWd, _ := os.Getwd()
	defer os.Chdir(originalWd)
	os.Chdir(tmpDir)

	// Create a directory and pass it as the path
	logDir := filepath.Join(tmpDir, "logs")
	os.MkdirAll(logDir, 0755)

	fm := NewFileManager()
	file, err := fm.CreateLogFile(logDir, "app")
	assert.NoError(t, err)
	defer file.Close()

	fm.mu.RLock()
	_, exists := fm.files[file.Name()]
	fm.mu.RUnlock()
	assert.True(t, exists, "File should be tracked in FileManager under file.Name() key")

	// Check that a file with a timestamp is created inside the directory
	entries, _ := os.ReadDir(logDir)
	assert.NotEmpty(t, entries)
	assert.True(t, strings.HasPrefix(entries[0].Name(), "app-"))
	assert.True(t, strings.HasSuffix(entries[0].Name(), ".log"))
}

// TestFileManager_ConcurrentAccess checks thread safety
func TestFileManager_ConcurrentAccess(t *testing.T) {
	fm := NewFileManager()
	tmpDir := t.TempDir()

	// Add and delete files in parallel
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			path := filepath.Join(tmpDir, fmt.Sprintf("test%d.log", idx))
			file, _ := os.Create(path)
			fm.add(path, file)
			time.Sleep(time.Millisecond)
			fm.delete(path)
			file.Close()
		}(i)
	}
	wg.Wait()

	// There must be no panic
	assert.Equal(t, 0, len(fm.files))
}

// TestFileManager_CreateLogFile_NonExistentParentDir checks that creating a log file under a
// missing parent directory fails with an error naming the parent directory, instead of creating
// directories implicitly or returning a nil file.
func TestFileManager_CreateLogFile_NonExistentParentDir(t *testing.T) {
	tmpDir := t.TempDir()

	nonExistentPath := filepath.Join(tmpDir, "nonexistent", "test.log")

	fm := NewFileManager()
	file, err := fm.CreateLogFile(nonExistentPath, "")

	if err == nil {
		if file != nil {
			file.Close()
		}
		t.Fatal("expected error for non-existent parent directory, got nil")
	}

	if !strings.Contains(err.Error(), "parent directory") {
		t.Errorf("expected error about parent directory, got: %v", err)
	}
}
