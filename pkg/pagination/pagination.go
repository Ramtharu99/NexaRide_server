package pagination

const (
	DefaultPageSize = 20
	MaxPageSize     = 50
)

// Params is embedded in query structs: ?page=2&page_size=20
type Params struct {
	Page     int `form:"page" json:"page" binding:"omitempty,min=1,max=10000"`
	PageSize int `form:"page_size" json:"page_size" binding:"omitempty,min=1,max=50"`
}

func (p *Params) Normalize() {
	if p.Page < 1 {
		p.Page = 1
	}
	if p.PageSize < 1 {
		p.PageSize = DefaultPageSize
	}
	if p.PageSize > MaxPageSize {
		p.PageSize = MaxPageSize
	}
}

func (p Params) Limit() int  { return p.PageSize }
func (p Params) Offset() int { return (p.Page - 1) * p.PageSize }

type Meta struct {
	Page       int `json:"page"`
	PageSize   int `json:"page_size"`
	Total      int `json:"total"`
	TotalPages int `json:"total_pages"`
}

// Page is the standard `data` payload for list endpoints.
type Page[T any] struct {
	Items      []T  `json:"items"`
	Pagination Meta `json:"pagination"`
}

func NewPage[T any](items []T, p Params, total int) Page[T] {
	if items == nil {
		items = []T{}
	}
	pages := 0
	if p.PageSize > 0 {
		pages = (total + p.PageSize - 1) / p.PageSize
	}
	return Page[T]{Items: items, Pagination: Meta{Page: p.Page, PageSize: p.PageSize, Total: total, TotalPages: pages}}
}
