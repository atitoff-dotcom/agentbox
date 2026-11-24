//go:build !windows

package cli

import "errors"

func pollF8WindowLock() (bool, string)    { return false, "" }
func getClipboardSeq() uint32             { return 0 }
func getClipboardText() (string, error) { return "", errors.New("windows only") }
func setClipboardText(text string) error { return errors.New("windows only") }
func sendPasteAndSubmit()               {}
