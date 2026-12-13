//go:build darwin || linux

package speech

import "github.com/ebitengine/purego"

func openSharedLibrary(path string) (uintptr, error) {
	return purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_GLOBAL)
}

func resolveSharedSymbol(handle uintptr, name string) (uintptr, error) {
	return purego.Dlsym(handle, name)
}
