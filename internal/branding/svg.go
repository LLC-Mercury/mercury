package branding

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"strings"
)

// A logo in SVG is checked, not rewritten: an SVG is a document that can run
// scripts, load other files and show other pages. CheckSVG accepts only a
// plain drawing: known drawing elements, no scripts, no event handlers, no
// links out and no external references. Anything else refuses the file. The
// public endpoint adds a second layer (a strict Content-Security-Policy with
// sandbox, nosniff, an image content type).

var svgElements = toSet("svg", "g", "path", "rect", "circle", "ellipse", "line", "polyline", "polygon", "text", "tspan",
	"defs", "lineargradient", "radialgradient", "stop", "clippath", "mask", "title", "desc", "symbol", "use", "style",
	"pattern", "metadata", "filter", "fegaussianblur", "feoffset", "feblend", "fecolormatrix", "femerge", "femergenode",
	"feflood", "fecomposite", "fedropshadow")

func toSet(v ...string) map[string]bool {
	m := make(map[string]bool, len(v))
	for _, x := range v {
		m[x] = true
	}
	return m
}

func svgBad(why string) error {
	return validation("file", "unsafe_svg", "the SVG is not allowed: "+why)
}

// CheckSVG reports why an SVG file is not safe to serve, or nil.
func CheckSVG(data []byte) error {
	if len(data) > MaxLogoBytes {
		return validation("file", "too_large", "the logo is larger than 512 KB")
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = true
	dec.Entity = nil // unknown entities are errors
	depth, root := 0, false
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return validation("file", "bad_image", "this is not a valid SVG or PNG, JPEG or WebP picture")
		}
		switch t := tok.(type) {
		case xml.Directive:
			return svgBad("DOCTYPE and ENTITY declarations")
		case xml.ProcInst:
			if t.Target != "xml" {
				return svgBad("processing instructions")
			}
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			if depth == 0 {
				if name != "svg" {
					return validation("file", "bad_image", "this is not a valid SVG or PNG, JPEG or WebP picture")
				}
				root = true
			}
			if !svgElements[name] {
				return svgBad("the element <" + name + ">")
			}
			if err := checkAttrs(name, t.Attr); err != nil {
				return err
			}
			depth++
		case xml.EndElement:
			depth--
		case xml.CharData:
			// The text of <style> is checked below, by element.
		}
	}
	if !root {
		return validation("file", "bad_image", "this is not a valid SVG or PNG, JPEG or WebP picture")
	}
	return checkStyles(data)
}

func checkAttrs(elem string, attrs []xml.Attr) error {
	for _, a := range attrs {
		n := strings.ToLower(a.Name.Local)
		v := strings.ToLower(strings.TrimSpace(a.Value))
		switch {
		case strings.HasPrefix(n, "on"):
			return svgBad("event handlers")
		case n == "href": // href and xlink:href
			if !strings.HasPrefix(v, "#") {
				return svgBad("links to other files or pages")
			}
		case n == "style":
			if err := checkCSS(v); err != nil {
				return err
			}
		case n == "src" || n == "srcdoc":
			return svgBad("external sources")
		case n == "base" && a.Name.Space == "http://www.w3.org/XML/1998/namespace":
			return svgBad("xml:base")
		}
		if strings.Contains(v, "javascript:") || strings.Contains(v, "data:text") || strings.Contains(v, "vbscript:") {
			return svgBad("script addresses")
		}
		if strings.Contains(v, "url(") && !onlyLocalURLs(v) {
			return svgBad("references to other files")
		}
	}
	return nil
}

// checkStyles looks at the text inside <style> elements.
func checkStyles(data []byte) error {
	dec := xml.NewDecoder(bytes.NewReader(data))
	in := false
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil
		}
		switch t := tok.(type) {
		case xml.StartElement:
			in = strings.EqualFold(t.Name.Local, "style")
		case xml.EndElement:
			in = false
		case xml.CharData:
			if in {
				if err := checkCSS(strings.ToLower(string(t))); err != nil {
					return err
				}
			}
		}
	}
}

func checkCSS(css string) error {
	if strings.Contains(css, "@import") || strings.Contains(css, "expression(") || strings.Contains(css, "javascript:") ||
		strings.Contains(css, "behavior:") || strings.Contains(css, "-moz-binding") || strings.Contains(css, "@namespace") {
		return svgBad("style rules that load other files or run code")
	}
	if strings.Contains(css, "url(") && !onlyLocalURLs(css) {
		return svgBad("style rules that load other files")
	}
	return nil
}

// onlyLocalURLs reports whether every url( in s points inside the document (#id).
func onlyLocalURLs(s string) bool {
	for {
		i := strings.Index(s, "url(")
		if i < 0 {
			return true
		}
		rest := strings.TrimLeft(s[i+4:], " \t\r\n'\"")
		if !strings.HasPrefix(rest, "#") {
			return false
		}
		s = rest
	}
}
