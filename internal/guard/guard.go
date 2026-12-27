// Package guard is the single panic barrier for nagi's background goroutines.
//
// nagi is built with -H=windowsgui: there is no console and nobody reads
// stderr. An unrecovered panic in *any* goroutine kills the whole process
// silently, taking running recordings and their cleanup with it. The HTTP
// handler's recover and main's deferred recover only cover their own
// goroutine, so every goroutine started elsewhere needs its own barrier.
//
// Before this package existed, main, engine, server and webview each carried
// a byte-for-byte copy of the same helper. Keep new goroutines on Go or Wrap
// instead of adding another local copy.
package guard

import (
	"log"
	"runtime/debug"
)

// Wrap returns a function that runs fn behind a panic barrier. Use it when
// the caller must start the goroutine itself (for example to keep a
// WaitGroup or a channel handshake in the same literal).
func Wrap(name string, fn func()) func() {
	return func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("%s goroutine panic：%v\n%s", name, r, debug.Stack())
			}
		}()
		fn()
	}
}

// Go starts fn in a new goroutine guarded by Wrap.
func Go(name string, fn func()) {
	go Wrap(name, fn)()
}
