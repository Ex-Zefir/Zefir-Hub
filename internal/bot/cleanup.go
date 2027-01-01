package bot

import (
	"context"
	"encoding/binary"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"
)

const replyLifetime = 5 * time.Minute

type replyID struct{ chat, id int64 }
type cleanupQueue struct {
	sync.Mutex
	deadlines map[replyID]int64
	db        *bolt.DB
	bucket    []byte
}

// Restore only message IDs and deadlines. Never store command text or tokens.
func (b *Bot) RestoreCleanup(db *bolt.DB) error {
	id, _, ok := strings.Cut(b.token, ":")
	if !ok || id == "" {
		return nil
	}
	q := &b.cleanup
	q.db = db
	q.bucket = []byte("telegram-replies-" + id)
	q.deadlines = make(map[replyID]int64)
	return db.View(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(q.bucket)
		if bucket == nil {
			return nil
		}
		return bucket.ForEach(func(k, v []byte) error {
			if len(k) == 16 && len(v) == 8 {
				key := replyID{int64(binary.BigEndian.Uint64(k)), int64(binary.BigEndian.Uint64(k[8:]))}
				if key.chat > 0 && key.id > 0 {
					q.deadlines[key] = int64(binary.BigEndian.Uint64(v))
				}
			}
			return nil
		})
	})
}

// Called with the queue locked. Telegram requests always run outside the lock.
func (q *cleanupQueue) set(k replyID, at int64) {
	if at == 0 {
		delete(q.deadlines, k)
	} else {
		if q.deadlines == nil {
			q.deadlines = make(map[replyID]int64)
		}
		q.deadlines[k] = at
	}
	if q.db == nil {
		return
	}
	err := q.db.Update(func(tx *bolt.Tx) error {
		bucket, err := tx.CreateBucketIfNotExists(q.bucket)
		if err != nil {
			return err
		}
		key := binary.BigEndian.AppendUint64(nil, uint64(k.chat))
		key = binary.BigEndian.AppendUint64(key, uint64(k.id))
		if at == 0 {
			return bucket.Delete(key)
		}
		return bucket.Put(key, binary.BigEndian.AppendUint64(nil, uint64(at)))
	})
	if err != nil {
		log.Print("telegram: не удалось сохранить таймер удаления")
	}
}

func (b *Bot) ExpireReply(chat, id int64) {
	if chat <= 0 || id <= 0 {
		return
	}
	q := &b.cleanup
	q.Lock()
	defer q.Unlock()
	q.set(replyID{chat, id}, time.Now().Add(replyLifetime).UnixMilli())
}

func (b *Bot) holdReply(chat, id int64) {
	if chat <= 0 || id <= 0 {
		return
	}
	q := &b.cleanup
	q.Lock()
	defer q.Unlock()
	q.set(replyID{chat, id}, 0)
}

func (b *Bot) removeCommand(ctx context.Context, chat, id int64) {
	if id <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if err := b.call(ctx, "deleteMessage", payload{"chat_id": chat, "message_id": id}, nil); err != nil {
		log.Printf("telegram deleteMessage: %v", err)
	}
}

func (b *Bot) cleanupLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			b.deleteExpired(ctx, time.Now())
		}
	}
}

func (b *Bot) deleteExpired(ctx context.Context, now time.Time) {
	q := &b.cleanup
	q.Lock()
	var due []replyID
	for k, at := range q.deadlines {
		if at <= now.UnixMilli() {
			due = append(due, k)
		}
	}
	q.Unlock()
	for _, k := range due {
		if ctx.Err() != nil {
			return
		}
		q.Lock()
		at, ok := q.deadlines[k]
		q.Unlock()
		if !ok || at > now.UnixMilli() {
			continue
		}
		err := b.call(ctx, "deleteMessage", payload{"chat_id": k.chat, "message_id": k.id}, nil)
		if ctx.Err() != nil {
			return
		}
		retry := RetryAfter(err)
		var api *apiError
		if err != nil && retry == 0 && (!errors.As(err, &api) || api.code >= 500) {
			retry = 30 * time.Second
		}
		q.Lock()
		if q.deadlines[k] == at {
			if retry > 0 {
				q.set(k, time.Now().Add(retry).UnixMilli())
			} else {
				q.set(k, 0)
			}
		}
		q.Unlock()
		if retry > 0 {
			return
		}
	}
}
