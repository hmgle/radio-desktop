// Command radio-speech-worker runs the isolated native sherpa-onnx worker
// process for packaged macOS builds so the main GUI app keeps strict Hardened
// Runtime library validation while only this helper loads SHA-256-verified
// sherpa-onnx shared libraries.
package main

import (
	"os"

	"radio-desktop/internal/speech"
)

func main() {
	os.Exit(speech.RunWorkerMain(os.Args[1:]))
}
