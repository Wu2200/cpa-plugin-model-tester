package plugin

import (
	"embed"
	"encoding/base64"
)

//go:embed web/index.html
var webFS embed.FS

var uiHTML = mustReadUI()

var pluginLogo = "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(pluginIconSVG))

func mustReadUI() []byte {
	data, err := webFS.ReadFile("web/index.html")
	if err != nil {
		panic(err)
	}
	return data
}

const pluginIconSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="#72787c" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M9 3h6"/><path d="M10 9h4"/><path d="M10 3v6l-4 9a2 2 0 0 0 1.8 2.8h8.4A2 2 0 0 0 18 18l-4-9V3"/><path d="M8 15h8"/></svg>`
