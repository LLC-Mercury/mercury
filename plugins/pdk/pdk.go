//go:build wasip1

// Package pdk is the guest side of Mercury's plugin ABI for plugins written in
// Go (GOOS=wasip1). A plugin exports two functions with //go:wasmexport:
//
//	describe() int32   // writes the manifest JSON with SetOutput
//	call() int32       // reads Input(), writes {"content": ..., "is_error": ...}
//
// and has an empty main. Build with
//
//	GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o plugin.wasm .
//
// See docs/plugins.md for the ABI.
package pdk

import (
	"encoding/json"
	"unsafe"
)

//go:wasmimport mercury input_len
func inputLen() int32

//go:wasmimport mercury input_read
func inputRead(ptr unsafe.Pointer, n int32) int32

//go:wasmimport mercury output_write
func outputWrite(ptr unsafe.Pointer, n int32)

//go:wasmimport mercury log
func logWrite(level int32, ptr unsafe.Pointer, n int32)

//go:wasmimport mercury http_request
func httpRequest(ptr unsafe.Pointer, n int32) int32

//go:wasmimport mercury http_response_read
func httpResponseRead(ptr unsafe.Pointer, n int32) int32

// Input returns the bytes the host passed to the call.
func Input() []byte {
	n := inputLen()
	if n <= 0 {
		return nil
	}
	buf := make([]byte, n)
	inputRead(unsafe.Pointer(&buf[0]), n)
	return buf
}

// SetOutput appends b to the call's output.
func SetOutput(b []byte) {
	if len(b) == 0 {
		return
	}
	outputWrite(unsafe.Pointer(&b[0]), int32(len(b)))
}

// Log levels.
const (
	Debug int32 = iota
	Info
	Warn
	Error
)

// Log sends a line to the host's capture of the plugin's log.
func Log(level int32, msg string) {
	if msg == "" {
		return
	}
	b := []byte(msg)
	logWrite(level, unsafe.Pointer(&b[0]), int32(len(b)))
}

// Request is an outgoing HTTP request. The host sends it only to the hosts
// the manifest lists.
type Request struct {
	Method  string            `json:"method,omitempty"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body,omitempty"`
}

// Response is the answer; Error is set when the host refused or could not
// send the request.
type Response struct {
	Status    int               `json:"status"`
	Headers   map[string]string `json:"headers,omitempty"`
	Body      string            `json:"body"`
	Truncated bool              `json:"truncated,omitempty"`
	Error     string            `json:"error,omitempty"`
}

// HTTP sends a request through the host.
func HTTP(req Request) Response {
	b, _ := json.Marshal(req)
	n := httpRequest(unsafe.Pointer(&b[0]), int32(len(b)))
	buf := make([]byte, n)
	if n > 0 {
		httpResponseRead(unsafe.Pointer(&buf[0]), n)
	}
	var resp Response
	if err := json.Unmarshal(buf, &resp); err != nil {
		resp.Error = "bad response from host"
	}
	return resp
}

// Call is what the host passes to call().
type Call struct {
	Tool      string            `json:"tool"`
	Arguments json.RawMessage   `json:"arguments"`
	Config    map[string]string `json:"config"`
}

// Result is what call() must write as its output.
type Result struct {
	Content string `json:"content"`
	IsError bool   `json:"is_error,omitempty"`
}

// Serve decodes the call, runs handler and writes the result. Use it as the
// whole body of call(); it returns the value call() should return.
func Serve(handler func(c Call) Result) int32 {
	var c Call
	if err := json.Unmarshal(Input(), &c); err != nil {
		SetOutput([]byte(`{"content":"bad input","is_error":true}`))
		return 1
	}
	res := handler(c)
	b, _ := json.Marshal(res)
	SetOutput(b)
	return 0
}

// Describe writes the manifest (any value that marshals to the manifest JSON).
func Describe(manifest any) int32 {
	b, err := json.Marshal(manifest)
	if err != nil {
		return 1
	}
	SetOutput(b)
	return 0
}
