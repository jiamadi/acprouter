//go:build cgo

package review

import (
	"time"

	"github.com/fsnotify/fsevents"
)

// Check verifies that this macOS binary includes the FSEvents bridge.
// The workspace volume is checked when a session opens.
func Check() error { return nil }

type fseventWatcher struct {
	stream *fsevents.EventStream
	drain  chan chan map[string]bool
	stop   chan struct{}
	done   chan struct{}
}

func watchCloneSource(source string) (cloneWatcher, error) {
	stream := &fsevents.EventStream{
		Paths: []string{source}, Latency: 100 * time.Millisecond,
		Flags: fsevents.FileEvents | fsevents.WatchRoot | fsevents.NoDefer,
	}
	if err := stream.Start(); err != nil {
		return nil, err
	}
	w := &fseventWatcher{stream: stream, drain: make(chan chan map[string]bool), stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(w.done)
		paths := make(map[string]bool)
		for {
			select {
			case events := <-stream.Events:
				for _, event := range events {
					rel, ok := Relative(source, event.Path)
					if event.Flags&(fsevents.MustScanSubDirs|fsevents.RootChanged|fsevents.EventIDsWrapped) != 0 || len(paths) >= 4096 {
						paths = map[string]bool{".": true}
						break
					}
					if ok && !excluded(rel) && !paths["."] {
						paths[rel] = true
					}
				}
			case reply := <-w.drain:
				reply <- paths
				paths = make(map[string]bool)
			case <-w.stop:
				return
			}
		}
	}()
	return w, nil
}

func (w *fseventWatcher) Changes() map[string]bool {
	// The collector stays available to receive callbacks during the flush.
	w.stream.Flush(true)
	reply := make(chan map[string]bool)
	w.drain <- reply
	return <-reply
}

func (w *fseventWatcher) Close() {
	w.stream.Stop()
	close(w.stop)
	<-w.done
}
