package session

import (
	"bytes"
	"sync"
)

type LogStore struct {
	mu        sync.Mutex
	buffers   map[string]*logRing
	followers map[string]map[*logFollower]struct{}
}

const (
	maxLogBytes    = 256 << 10
	maxLogLines    = 2000
	followerBuffer = 64
)

type logRing struct {
	data []byte
}

func newLogStore() *LogStore {
	return &LogStore{
		buffers:   make(map[string]*logRing),
		followers: make(map[string]map[*logFollower]struct{}),
	}
}

func (s *LogStore) Append(allocation string, chunk []byte) {
	if len(chunk) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	buffer, ok := s.buffers[allocation]
	if !ok {
		buffer = &logRing{}
		s.buffers[allocation] = buffer
	}
	buffer.data = append(buffer.data, chunk...)
	if len(buffer.data) > maxLogBytes {
		// Trim at a line boundary so a follower never starts mid-line.
		cut := len(buffer.data) - maxLogBytes
		if index := bytes.IndexByte(buffer.data[cut:], '\n'); index >= 0 {
			cut += index + 1
		}
		buffer.data = append(buffer.data[:0], buffer.data[cut:]...)
	}
	for follower := range s.followers[allocation] {
		if !follower.send(chunk) {
			delete(s.followers[allocation], follower)
			follower.close()
		}
	}
}

func (s *LogStore) Tail(allocation string, lines int) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	buffer, ok := s.buffers[allocation]
	if !ok {
		return nil
	}
	if lines <= 0 || lines > maxLogLines {
		lines = maxLogLines
	}
	data := buffer.data
	end := len(data)
	if end > 0 && data[end-1] == '\n' {
		end--
	}
	for i := 0; i < lines; i++ {
		index := bytes.LastIndexByte(data[:end], '\n')
		if index < 0 {
			return append([]byte(nil), data...)
		}
		end = index
	}
	return append([]byte(nil), data[end+1:]...)
}

func (s *LogStore) Follow(allocation string) (<-chan []byte, func()) {
	follower := &logFollower{chunks: make(chan []byte, followerBuffer)}
	s.mu.Lock()
	s.followers[allocation] = withFollower(s.followers[allocation], follower)
	s.mu.Unlock()
	stop := func() {
		s.mu.Lock()
		delete(s.followers[allocation], follower)
		s.mu.Unlock()
		follower.close()
	}
	return follower.chunks, stop
}

func withFollower(set map[*logFollower]struct{}, follower *logFollower) map[*logFollower]struct{} {
	if set == nil {
		set = make(map[*logFollower]struct{})
	}
	set[follower] = struct{}{}
	return set
}

type logFollower struct {
	chunks chan []byte
	once   sync.Once
}

func (f *logFollower) send(chunk []byte) bool {
	select {
	case f.chunks <- append([]byte(nil), chunk...):
		return true
	default:
		return false
	}
}

func (f *logFollower) close() {
	f.once.Do(func() { close(f.chunks) })
}
