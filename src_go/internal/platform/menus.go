package platform

// MenuStateIsLive reports whether the menu bar asks an item for its check mark
// and its enabled state each time it is shown, so that only a changed label
// needs the menu rebuilt.
//
// True on macOS: the menu is AppKit's, and Fyne answers both questions from
// the item itself when the menu opens (validateMenuItem in its
// menu_darwin.m) — it never writes either into the native item. Elsewhere
// Fyne draws the menu itself from what it was given at the last rebuild, so
// the answer is no and every change is a rebuild.
func MenuStateIsLive() bool { return menuStateIsLiveFor(runtimeGOOS()) }

func menuStateIsLiveFor(goos string) bool { return goos == "darwin" }
