package main

import (
	"fmt"
	"maps"
	"slices"
)

type download struct {
	id          uint64
	url, path   string
	status      uint8
	done, total uint64
}

func (d *download) String() string {
	status := [...]string{"downloading", "paused", "done", "cancelled", "failed"}[min(d.status, 4)]
	if d.status == 0 && d.total > 0 {
		status = fmt.Sprintf("%d%%", d.done*100/d.total)
	}
	return status + " " + d.path
}

func (h *hub) downloadChanged(d *decoder) {
	n := &download{id: d.u64()}
	d.u8() // private
	n.url = d.str()
	d.bool() // the URL is of a blob
	n.path, n.status, n.done = d.str(), d.u8(), d.u64()
	if d.bool() {
		n.total = d.u64()
	}
	if d.err != nil {
		return
	}
	h.mu.Lock()
	if i := slices.IndexFunc(h.downloads, func(o *download) bool { return o.id == n.id }); i >= 0 {
		h.downloads[i] = n
	} else {
		h.downloads = append(h.downloads, n)
	}
	listeners := slices.Collect(maps.Values(h.downloading))
	h.mu.Unlock()
	for _, f := range listeners {
		f(n)
	}
	h.wake()
}

func (h *hub) watchDownloads(key any, f func(*download)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.downloading == nil {
		h.downloading = map[any]func(*download){}
	}
	if f == nil {
		delete(h.downloading, key)
	} else {
		h.downloading[key] = f
	}
}

func (h *hub) downloadList() []*download {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.downloads)
}

func (h *hub) cancelDownload(id uint64) error {
	e := begin("cancel_download")
	e.u64(id)
	return h.conn.send(e.data, nil)
}
