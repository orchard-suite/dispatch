package server

import (
	"embed"
	"net/http"

	"github.com/orchard-suite/platformkit/v3/guard"
)

// A Home Screen or a desktop install fetches the icon and the manifest a
// page names. The device fetches them without a session, so both the desk
// and the status page serve them to anyone, ahead of any sign-in check.
//
//go:embed install
var installFS embed.FS

// installFiles maps each path a device fetches to its content type.
var installFiles = map[string]string{
	"/apple-touch-icon.png": "image/png",
	"/icon-192.png":         "image/png",
	"/icon-512.png":         "image/png",
	"/manifest.webmanifest": "application/manifest+json",
}

// serveInstall adds the install files to mux, outside any gate, and names
// their doors.
func serveInstall(mux *guard.Mux) []guard.Door {
	var doors []guard.Door
	for path, kind := range installFiles {
		body, err := installFS.ReadFile("install" + path)
		if err != nil {
			panic(err)
		}
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", kind)
			w.Header().Set("Cache-Control", "public, max-age=86400")
			w.Write(body)
		})
		doors = append(doors, guard.Door{Pattern: "GET " + path, Why: "A phone installing the app asks for its icons and manifest with no session."})
	}
	return doors
}
