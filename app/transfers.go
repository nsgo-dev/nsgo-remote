package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nsgo-dev/nsgo-remote/app/locales"
	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/server"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/ui"
)

// transferRow is a file transfer a user sent either way, as the app shows
// it; clipboard transfers go unshown.
type transferRow struct {
	ID       uint32
	Incoming bool
	Name     string // the top entry being sent
	Bytes    int64
	Total    int64
	Failed   string // why it failed, once it did
}

// transfers are the transfers of a session window or the server, in the
// order they started.
type transfers struct {
	rows *core.Signal[[]transferRow]
}

func newTransfers(cx *core.Scope) *transfers {
	return &transfers{rows: core.NewSignalFunc[[]transferRow](cx, nil, slices.Equal)}
}

// update shows a transfer's progress on the graph's goroutine: a running
// one in place, one kept or canceled gone, and one that failed with why
// until dismissed.
func (ts *transfers) update(id uint32, clipboard, incoming bool, name string, bytes, total int64, done bool, err error) {
	if clipboard {
		return
	}
	ts.rows.Update(func(rows []transferRow) []transferRow {
		rows = slices.Clone(rows)
		i := slices.IndexFunc(rows, func(r transferRow) bool { return r.ID == id })
		if done && (err == nil || errors.Is(err, client.ErrCanceled)) {
			if i >= 0 {
				rows = slices.Delete(rows, i, i+1)
			}
			return rows
		}
		if i < 0 {
			rows = append(rows, transferRow{ID: id, Incoming: incoming})
			i = len(rows) - 1
		}
		r := &rows[i]
		if top, _, _ := strings.Cut(name, "/"); top != "" {
			r.Name = top
		}
		r.Bytes, r.Total = bytes, total
		if done {
			r.Failed = err.Error()
		}
		return rows
	})
}

// client takes a client session's transfer.
func (ts *transfers) client(t client.Transfer) {
	ts.update(t.ID, t.Clipboard, t.Incoming, t.Name, t.Bytes, t.Total, t.Done, t.Err)
}

// server takes a server session's transfer.
func (ts *transfers) server(t server.Transfer) {
	ts.update(t.ID, t.Clipboard, t.Incoming, t.Name, t.Bytes, t.Total, t.Done, t.Err)
}

// dismiss forgets a failed transfer.
func (ts *transfers) dismiss(id uint32) {
	ts.rows.Update(func(rows []transferRow) []transferRow {
		return slices.DeleteFunc(slices.Clone(rows), func(r transferRow) bool { return r.ID == id })
	})
}

// clear forgets every transfer, as their session ended.
func (ts *transfers) clear() { ts.rows.Set(nil) }

// percent is how far r is, from 0 to 100.
func (r transferRow) percent() int {
	if r.Total <= 0 {
		return 0
	}
	return int(min(r.Bytes*100/r.Total, 100))
}

// name is r's name, or an ellipsis before its first entry.
func (r transferRow) name() string {
	if r.Name == "" {
		return "…"
	}
	return r.Name
}

// formatSize says a size in bytes in decimal units, as Finder and Files
// do.
func formatSize(n int64) string {
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	v, i := float64(n)/unit, 0
	for v >= unit && i < 4 {
		v /= unit
		i++
	}
	return fmt.Sprintf("%.1f %cB", v, "kMGTP"[i])
}

// transferList shows ts over a session's picture at its bottom right, each
// with a button that cancels it, or dismisses it once it failed.
func transferList(cx *core.Scope, ts *transfers, cancel func(id uint32)) core.Node {
	colors := ui.ColorsOf(cx)
	return core.View{
		Style: core.Style{Position: core.Absolute, Right: core.Pt(12), Bottom: core.Pt(12), Width: core.Pt(300), Gap: 8},
		Children: []core.Node{core.Each(ts.rows.Get, func(r transferRow) uint32 { return r.ID },
			func(cx *core.Scope, row func() transferRow, _ func() int) core.Node {
				id := core.Untracked(cx, row).ID
				return core.View{
					TestID: fmt.Sprint("transfer:", id),
					Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 10, Padding: core.Symmetric(8, 10),
						CornerRadius: 10, BorderWidth: 1},
					StyleFunc: func() core.Style {
						return core.Style{Background: colors.Surface(), BorderColor: colors.Line()}
					},
					Children: []core.Node{
						core.Icon{
							SVGFunc: func() *core.SVG {
								if row().Incoming {
									return lucide.Download()
								}
								return lucide.Upload()
							},
							StyleFunc: func() core.Style { return core.Style{Width: core.Pt(16), Height: core.Pt(16), Color: colors.Muted()} },
						},
						core.View{Style: core.Style{FlexGrow: 1, FlexShrink: core.Shrink(1), Gap: 4}, Children: []core.Node{
							core.Text{
								ContentFunc: func() string { return row().name() },
								Style:       core.Style{FontSize: 13, FontWeight: ui.Medium, NumberOfLines: 1, TextOverflow: core.EllipsizeMiddle},
								StyleFunc:   func() core.Style { return core.Style{Color: colors.Text()} },
							},
							core.Show{
								When: func() bool { return row().Failed == "" },
								Then: func(cx *core.Scope) core.Node {
									return ui.Progress{
										Value: func() float32 { return float32(row().percent()) },
										Label: locales.Transfer(cx),
									}
								},
							},
							core.Text{
								ContentFunc: func() string {
									r := row()
									if r.Failed != "" {
										return locales.TransferFailed(cx, r.Failed)
									}
									return locales.TransferProgress(cx, formatSize(r.Bytes), formatSize(r.Total))
								},
								Style:     core.Style{FontSize: 11, FontVariant: core.FontTabularNums, NumberOfLines: 2},
								StyleFunc: func() core.Style { return core.Style{Color: colors.Muted()} },
							},
						}},
						ui.IconButton{
							Icon:    lucide.X,
							Variant: ui.IconButtonGhost,
							TestID:  fmt.Sprint("cancel:", id),
							LabelFunc: func() string {
								if row().Failed != "" {
									return locales.Close(cx)
								}
								return locales.Cancel(cx)
							},
							OnPress: func() {
								if core.Untracked(cx, row).Failed != "" {
									ts.dismiss(id)
								} else {
									cancel(id)
								}
							},
						},
					},
				}
			})},
	}
}

// sendPicked asks the user for files and sends those picked with send.
func sendPicked(cx *core.Scope, title string, send func(paths []string)) {
	cx.PickFiles(core.PickFilesOptions{Multiple: true, Title: title}, func(files []core.File, err error) {
		var paths []string
		for _, f := range files {
			if f.Path != "" {
				paths = append(paths, f.Path)
			}
		}
		if len(paths) > 0 {
			send(paths)
		}
	})
}
