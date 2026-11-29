package ortenv

import (
	"fmt"
	"os"
	"sync"

	ort "github.com/yalue/onnxruntime_go"
)

var (
	initOnce sync.Once
	initErr  error
)

// EnsureInitialized configures the shared ONNX Runtime library once per process.
func EnsureInitialized(libPath string) error {
	initOnce.Do(func() {
		if libPath != "" {
			if _, err := os.Stat(libPath); err != nil {
				initErr = fmt.Errorf("onnxruntime shared library not found at %s: %w", libPath, err)
				return
			}
			ort.SetSharedLibraryPath(libPath)
		}
		if err := ort.InitializeEnvironment(); err != nil {
			initErr = fmt.Errorf("initialize onnxruntime: %w", err)
			return
		}
	})
	return initErr
}
