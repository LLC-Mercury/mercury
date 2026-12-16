package web

import "io/fs"

// EmbedScript returns the website widget built by `npm run build` (embed.js
// in the build output): the script itself under "" and its precompressed
// copies under "gzip" and "br". It is nil when the widget was not built.
func EmbedScript() map[string][]byte {
	sub, _ := fs.Sub(dist, "dist")
	raw, err := fs.ReadFile(sub, "embed.js")
	if err != nil || len(raw) == 0 {
		return nil
	}
	out := map[string][]byte{"": raw}
	if b, err := fs.ReadFile(sub, "embed.js.gz"); err == nil {
		out["gzip"] = b
	}
	if b, err := fs.ReadFile(sub, "embed.js.br"); err == nil {
		out["br"] = b
	}
	return out
}
