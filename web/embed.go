package web

import "embed"

//go:embed html/*.html
var Templates embed.FS

//go:embed css/*.css js/*.js
var Static embed.FS

//go:embed starter/filter.js
var StarterFilter string
