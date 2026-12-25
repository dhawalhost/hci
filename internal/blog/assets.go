package blog

import "net/http"

// Assets serves the blog's stylesheet (/style.css), effects (/effects/) and fonts (/fonts/) for
// programs that preview posts, such as the editor.
func Assets() http.Handler {
	mux := http.NewServeMux()
	serve := func(path, file, contentType string) {
		b, err := files.ReadFile(file)
		if err != nil {
			panic(err) // the file is embedded at build time
		}
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", contentType)
			_, _ = w.Write(b)
		})
	}
	serve("/style.css", "static/style.css", "text/css; charset=utf-8")
	serve("/fonts/bricolage-1.ttf", "static/bricolage-1.ttf", "font/ttf")
	serve("/fonts/OFL.txt", "static/OFL.txt", "text/plain; charset=utf-8")
	effectRoutes(mux)
	return mux
}
