package entity

import (
	"time"

	"github.com/uptrace/bun"
)

// Note is an owner-scoped CRUD example. It deliberately has no User relation,
// so serializing a note never loads or exposes account credentials.
type Note struct {
	bun.BaseModel `bun:"table:notes,alias:n"`

	ID        int64      `bun:"id,pk,autoincrement" json:"id,string"`
	OwnerID   int64      `bun:"owner_id,notnull" json:"ownerId,string"`
	Title     string     `bun:"title,notnull" json:"title"`
	Content   string     `bun:"content,notnull" json:"content"`
	Completed bool       `bun:"completed,notnull,default:false" json:"completed"`
	CreatedAt time.Time  `bun:"created_at,notnull,default:current_timestamp" json:"createdAt"`
	UpdatedAt time.Time  `bun:"updated_at,notnull,default:current_timestamp" json:"updatedAt"`
	DeletedAt *time.Time `bun:"deleted_at,soft_delete,nullzero" json:"-"`
}

const (
	NoteTitleMaxLength   = 200
	NoteContentMaxLength = 10000
	NoteKeywordMaxLength = 200
)
