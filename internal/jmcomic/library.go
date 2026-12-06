package jmcomic

import (
	"encoding/json"
	"errors"
	"log"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Library 独占作品收藏和阅读进度的原子存储。
type Library struct {
	mu      sync.RWMutex            // 保护内存记录和磁盘写入。
	path    string                  // 持久化文件，空值仅保存在内存。
	entries map[string]LibraryEntry // 按作品编号索引的记录。
}

// OpenLibrary 读取既有书架，损坏文件返回错误并保持原文件。
func OpenLibrary(path string) (*Library, error) {
	l := &Library{path: path, entries: map[string]LibraryEntry{}}
	if path == "" {
		return l, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, failure("JM_LIBRARY_READ", "漫画书架读取失败，请检查文件权限")
	}
	if err = json.Unmarshal(b, &l.entries); err != nil || l.entries == nil {
		return nil, failure("JM_LIBRARY_FORMAT", "漫画书架文件损坏，原文件已保留")
	}
	for id, e := range l.entries {
		if !validID(id) || e.Album.ID != id || e.Progress.Page < 0 {
			return nil, failure("JM_LIBRARY_RECORD", "漫画书架记录无效，原文件已保留")
		}
	}
	return l, nil
}

// cloneAlbum 隔离 UI 和存储之间的切片所有权。
func cloneAlbum(a Album) Album {
	a.Authors = append([]string(nil), a.Authors...)
	a.Tags = append([]string(nil), a.Tags...)
	a.Chapters = append([]Chapter(nil), a.Chapters...)
	return a
}

// Entry 返回指定作品的记录副本。
func (l *Library) Entry(id string) (LibraryEntry, bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	e, ok := l.entries[id]
	e.Album = cloneAlbum(e.Album)
	return e, ok
}

// IsFavorite 返回本地收藏状态。
func (l *Library) IsFavorite(id string) bool { e, ok := l.Entry(id); return ok && e.Favorite }

// Entries 按最近阅读时间返回收藏或阅读历史。
func (l *Library) Entries(favorites bool) []LibraryEntry {
	l.mu.RLock()
	defer l.mu.RUnlock()
	var out []LibraryEntry
	for _, e := range l.entries {
		if favorites && !e.Favorite || !favorites && e.Progress.ChapterID == "" {
			continue
		}
		e.Album = cloneAlbum(e.Album)
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Progress.UpdatedAt.Equal(out[j].Progress.UpdatedAt) {
			return out[i].Album.ID < out[j].Album.ID
		}
		return out[i].Progress.UpdatedAt.After(out[j].Progress.UpdatedAt)
	})
	return out
}

// save 仅在临时文件完整关闭并替换成功后更新内存。
func (l *Library) save(next map[string]LibraryEntry) error {
	if l.path != "" {
		if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
			return failure("JM_LIBRARY_DIRECTORY", "无法创建漫画书架目录")
		}
		b, err := json.MarshalIndent(next, "", "  ")
		if err != nil {
			return failure("JM_LIBRARY_ENCODE", "漫画书架编码失败")
		}
		f, err := os.CreateTemp(filepath.Dir(l.path), ".jmcomic-*.tmp")
		if err != nil {
			return failure("JM_LIBRARY_TEMP", "无法创建漫画书架临时文件")
		}
		name := f.Name()
		defer os.Remove(name)
		if _, err = f.Write(b); err != nil {
			f.Close()
			return failure("JM_LIBRARY_WRITE", "漫画书架写入失败")
		}
		if err = f.Sync(); err != nil {
			f.Close()
			return failure("JM_LIBRARY_SYNC", "漫画书架同步失败")
		}
		if err = f.Close(); err != nil {
			return failure("JM_LIBRARY_CLOSE", "漫画书架保存失败")
		}
		if err = os.Rename(name, l.path); err != nil {
			return failure("JM_LIBRARY_REPLACE", "漫画书架替换失败，原文件已保留")
		}
	}
	l.entries = next
	return nil
}

// SetFavorite 原子保存收藏，不把保存失败伪装成成功。
func (l *Library) SetFavorite(a Album, favorite bool) error {
	if !validID(a.ID) {
		return failure("JM_LIBRARY_ALBUM", "无法保存无效作品编号")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	next := maps.Clone(l.entries)
	e := next[a.ID]
	e.Album = cloneAlbum(a)
	e.Favorite = favorite
	next[a.ID] = e
	if err := l.save(next); err != nil {
		return err
	}
	log.Printf("JMComic：作品 %s 收藏状态已保存 %t", a.ID, favorite)
	return nil
}

// UpdateAlbum 刷新已有作品元数据，保留收藏状态、阅读位置和阅读时间。
func (l *Library) UpdateAlbum(a Album) error {
	if !validID(a.ID) {
		return failure("JM_LIBRARY_UPDATE_ALBUM", "无法更新无效作品编号的书架信息")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[a.ID]
	if !ok {
		return nil
	}
	// 详情暂时缺图时保留既有封面，不能用空值擦除列表中取得的封面。
	if a.Cover == "" {
		a.Cover = e.Album.Cover
	}
	e.Album = cloneAlbum(a)
	next := maps.Clone(l.entries)
	next[a.ID] = e
	if err := l.save(next); err != nil {
		return err
	}
	log.Printf("JMComic：作品 %s 书架信息已更新，收藏和阅读位置已保留", a.ID)
	return nil
}

// SetProgress 保存合法续读位置并保留该作品的收藏状态。
func (l *Library) SetProgress(a Album, p Progress) error {
	if !validID(a.ID) || !validID(p.ChapterID) || p.Page < 1 {
		return failure("JM_LIBRARY_PROGRESS", "漫画阅读位置无效")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	next := maps.Clone(l.entries)
	e := next[a.ID]
	e.Album = cloneAlbum(a)
	p.UpdatedAt = time.Now()
	e.Progress = p
	next[a.ID] = e
	return l.save(next)
}
