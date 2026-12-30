package engine

import (
	"container/list"
	"hash/fnv"
	"sync"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/store"
	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
)

type checkKey struct {
	rev      store.Revision
	objType  string
	objID    string
	relation string
	subjType string
	subjID   string
	subjRel  string
}

func makeCheckKey(rev store.Revision, obj tuple.ObjectRef, rel string, subj tuple.SubjectRef) checkKey {
	return checkKey{
		rev:      rev,
		objType:  obj.Type,
		objID:    obj.ID,
		relation: rel,
		subjType: subj.Type,
		subjID:   subj.ID,
		subjRel:  subj.Relation,
	}
}

func (k checkKey) hash() uint64 {
	h := fnv.New64a()
	var buf [8]byte
	v := uint64(k.rev)
	buf[0] = byte(v)
	buf[1] = byte(v >> 8)
	buf[2] = byte(v >> 16)
	buf[3] = byte(v >> 24)
	buf[4] = byte(v >> 32)
	buf[5] = byte(v >> 40)
	buf[6] = byte(v >> 48)
	buf[7] = byte(v >> 56)
	_, _ = h.Write(buf[:])
	_, _ = h.Write([]byte(k.objType))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(k.objID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(k.relation))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(k.subjType))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(k.subjID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(k.subjRel))
	return h.Sum64()
}

type lruEntry struct {
	key     checkKey
	allowed bool
}

type cacheShard struct {
	mu    sync.Mutex
	cap   int
	items map[checkKey]*list.Element
	order *list.List
}

func newCacheShard(capacity int) *cacheShard {
	return &cacheShard{
		cap:   capacity,
		items: make(map[checkKey]*list.Element, min(capacity, 1024)),
		order: list.New(),
	}
}

func (s *cacheShard) get(k checkKey) (bool, bool) {
	s.mu.Lock()
	el, ok := s.items[k]
	if !ok {
		s.mu.Unlock()
		return false, false
	}
	s.order.MoveToFront(el)
	val := el.Value.(*lruEntry).allowed
	s.mu.Unlock()
	return val, true
}

func (s *cacheShard) put(k checkKey, allowed bool) {
	s.mu.Lock()
	if el, ok := s.items[k]; ok {
		el.Value.(*lruEntry).allowed = allowed
		s.order.MoveToFront(el)
		s.mu.Unlock()
		return
	}
	el := s.order.PushFront(&lruEntry{key: k, allowed: allowed})
	s.items[k] = el
	if s.order.Len() > s.cap {
		back := s.order.Back()
		if back != nil {
			s.order.Remove(back)
			delete(s.items, back.Value.(*lruEntry).key)
		}
	}
	s.mu.Unlock()
}

type shardedCache struct {
	shards []*cacheShard
}

func newShardedCache(totalCap, numShards int) *shardedCache {
	if totalCap <= 0 {
		return nil
	}
	if numShards <= 0 {
		numShards = 32
	}
	perShard := totalCap / numShards
	if perShard < 1 {
		perShard = 1
	}
	shards := make([]*cacheShard, numShards)
	for i := range shards {
		shards[i] = newCacheShard(perShard)
	}
	return &shardedCache{shards: shards}
}

func (c *shardedCache) get(k checkKey) (bool, bool) {
	if c == nil {
		return false, false
	}
	return c.shards[k.hash()%uint64(len(c.shards))].get(k)
}

func (c *shardedCache) put(k checkKey, allowed bool) {
	if c == nil {
		return
	}
	c.shards[k.hash()%uint64(len(c.shards))].put(k, allowed)
}
