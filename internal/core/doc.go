// Package core is hago's kernel: contexts, the event bus, the state
// machine, the service registry and the instance lifecycle, with the
// semantics of homeassistant/core.py.
//
// Concurrency model: Home Assistant runs everything on one asyncio loop, so
// events are observed in a total order. hago keeps that order without a
// loop: firing an event appends it to a queue, and whichever goroutine finds
// no dispatch in progress becomes the dispatcher and drains the queue,
// running listeners synchronously and in registration order. Events fired by
// listeners (or by other goroutines while a dispatch runs) are queued and
// delivered after the current event, as in HA. Listeners therefore must not
// block; long work belongs in its own goroutine.
package core
