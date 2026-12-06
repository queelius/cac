package tmux

import _ "embed"

// DefaultTmuxConf is the clean, commented tmux config used for the cac socket.
//
//go:embed tmux.conf
var DefaultTmuxConf string
