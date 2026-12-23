package web

import "embed"

// Assets contains the zero-dependency vanilla HTML/CSS/JS web UI files.
//
//go:embed index.html app.css app.js
var Assets embed.FS
