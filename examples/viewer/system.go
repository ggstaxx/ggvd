package main

import (
	"fmt"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/sckit"
	"github.com/ggstaxx/ggvd/wgc"
)

// system lists the screens and the windows that macOS or Windows
// captures, by the names the list of sources shows, with what opens
// each. On another system there are none.
func system() (names []string, open map[string]func() (ggvd.Source, error)) {
	open = map[string]func() (ggvd.Source, error){}
	add := func(name string, f func() (ggvd.Source, error)) {
		for n := 2; open[name] != nil; n++ {
			name = fmt.Sprintf("%s (%d)", name, n)
		}
		names = append(names, name)
		open[name] = f
	}
	if displays, err := sckit.Displays(); err == nil {
		for i, d := range displays {
			add(fmt.Sprintf("Display %d, %dx%d", i+1, d.Width, d.Height), func() (ggvd.Source, error) {
				return sckit.Open(sckit.Options{Display: d.ID, Cursor: true})
			})
		}
		if windows, err := sckit.Windows(); err == nil {
			for _, w := range windows {
				if w.Title == "" || !w.OnScreen || w.Layer != 0 {
					continue
				}
				add(fmt.Sprintf("Window: %s, %s", w.App, w.Title), func() (ggvd.Source, error) {
					return sckit.Open(sckit.Options{Window: w.ID, Cursor: true})
				})
			}
		}
	}
	if displays, err := wgc.Displays(); err == nil {
		for _, d := range displays {
			add(fmt.Sprintf("Display %s, %dx%d", d.Name, d.Width, d.Height), func() (ggvd.Source, error) {
				return wgc.Open(wgc.Options{Display: d.ID, Cursor: true})
			})
		}
		if windows, err := wgc.Windows(); err == nil {
			for _, w := range windows {
				add("Window: "+w.Title, func() (ggvd.Source, error) {
					return wgc.Open(wgc.Options{Window: w.ID, Cursor: true})
				})
			}
		}
	}
	return names, open
}
