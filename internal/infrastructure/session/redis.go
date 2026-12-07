package session

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/redis/go-redis/v9"
)

// RedisStore shares sessions between replicas. Scripts operate on one key, so
// Redis Cluster works without cross-slot transactions. Commands are bounded to
// two seconds unless the caller's deadline is shorter.
type RedisStore struct {
	client redis.UniversalClient
	prefix string
}

var errRedisClientUnavailable = errors.New("redis session client is unavailable")

func (r *RedisStore) clientOrError() (redis.UniversalClient, error) {
	if r == nil || r.client == nil {
		return nil, errRedisClientUnavailable
	}
	// UniversalClient can hold a typed nil *redis.Client, as happens when a
	// caller passes an optional client before Redis has been initialized.
	if value := reflect.ValueOf(r.client); value.Kind() == reflect.Ptr && value.IsNil() {
		return nil, errRedisClientUnavailable
	}
	return r.client, nil
}

func NewRedisStore(client redis.UniversalClient, prefix string) *RedisStore {
	if prefix == "" {
		prefix = "minigo:sessions:"
	}
	return &RedisStore{client: client, prefix: prefix}
}

var createSessionScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 1 then return 0 end
redis.call('SET', KEYS[1], ARGV[1])
redis.call('PEXPIREAT', KEYS[1], ARGV[2])
return 1
`)

var rotateSessionScript = redis.NewScript(`
local raw = redis.call('GET', KEYS[1])
if not raw then return {0} end
local s = cjson.decode(raw)
if tonumber(ARGV[1]) >= tonumber(s.expiresMillis) then
  redis.call('DEL', KEYS[1])
  return {0}
end
if s.familyHash ~= ARGV[2] then return {1} end
if s.refreshHash ~= ARGV[3] then
  redis.call('DEL', KEYS[1])
  return {2}
end
if ARGV[4] == '' or ARGV[4] == ARGV[3] then return {1} end
s.refreshHash = ARGV[4]
local updated = cjson.encode(s)
redis.call('SET', KEYS[1], updated)
redis.call('PEXPIREAT', KEYS[1], s.expiresMillis)
return {3, updated}
`)

type redisSession struct {
	Session
	ExpiresMillis int64 `json:"expiresMillis"`
}

func (r *RedisStore) Create(ctx context.Context, value Session) error {
	client, err := r.clientOrError()
	if err != nil {
		return err
	}
	if value.ID == "" || value.UserID <= 0 || value.FamilyHash == "" || value.RefreshHash == "" || !value.ExpiresAt.After(time.Now()) {
		return ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	raw, err := json.Marshal(redisSession{Session: value, ExpiresMillis: value.ExpiresAt.UnixMilli()})
	if err != nil {
		return err
	}
	created, err := createSessionScript.Run(ctx, client, []string{r.prefix + value.ID}, raw, value.ExpiresAt.UnixMilli()).Int()
	if err != nil {
		return err
	}
	if created == 0 {
		return ErrExists
	}
	return nil
}
func (r *RedisStore) Get(ctx context.Context, id string) (Session, error) {
	client, err := r.clientOrError()
	if err != nil {
		return Session{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	raw, err := client.Get(ctx, r.prefix+id).Bytes()
	if errors.Is(err, redis.Nil) {
		return Session{}, ErrNotFound
	}
	if err != nil {
		return Session{}, err
	}
	var value redisSession
	if err := json.Unmarshal(raw, &value); err != nil {
		return Session{}, err
	}
	if !value.ExpiresAt.After(time.Now()) {
		return Session{}, ErrNotFound
	}
	return value.Session, nil
}
func (r *RedisStore) Rotate(ctx context.Context, id, familyHash, currentHash, nextHash string, now time.Time) (Session, error) {
	client, err := r.clientOrError()
	if err != nil {
		return Session{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	result, err := rotateSessionScript.Run(ctx, client, []string{r.prefix + id}, now.UnixMilli(), familyHash, currentHash, nextHash).Slice()
	if err != nil {
		return Session{}, err
	}
	if len(result) == 0 {
		return Session{}, errors.New("unexpected Redis session result")
	}
	switch result[0] {
	case int64(0):
		return Session{}, ErrNotFound
	case int64(1):
		return Session{}, ErrInvalid
	case int64(2):
		return Session{}, ErrReplay
	case int64(3):
		if len(result) != 2 {
			return Session{}, errors.New("invalid Redis session rotation result")
		}
		raw, ok := result[1].(string)
		if !ok {
			return Session{}, errors.New("invalid Redis session data")
		}
		var value redisSession
		if err := json.Unmarshal([]byte(raw), &value); err != nil {
			return Session{}, err
		}
		return value.Session, nil
	default:
		return Session{}, errors.New("unknown Redis session result")
	}
}
func (r *RedisStore) Revoke(ctx context.Context, id string) error {
	client, err := r.clientOrError()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return client.Del(ctx, r.prefix+id).Err()
}
