package domain

import "time"

type Status string

const (
	StatusOrdered    Status = "ordered"
	StatusPlanned    Status = "planned"
	StatusCapturing  Status = "capturing"
	StatusProcessing Status = "processing"
	StatusReady      Status = "ready"
	StatusFailed     Status = "failed"
)

// predecessors — из каких статусов разрешён переход в данный.
// Переход только вперёд по цепочке, пропуск шагов допустим
// (например, потерянное сообщение planned), откат — нет.
var predecessors = map[Status][]Status{
	StatusPlanned:    {StatusOrdered},
	StatusCapturing:  {StatusOrdered, StatusPlanned},
	StatusProcessing: {StatusOrdered, StatusPlanned, StatusCapturing},
	StatusReady:      {StatusOrdered, StatusPlanned, StatusCapturing, StatusProcessing},
	StatusFailed:     {StatusOrdered, StatusPlanned, StatusCapturing},
}

func (s Status) Valid() bool {
	if s == StatusOrdered {
		return true
	}
	_, ok := predecessors[s]
	return ok
}

// Predecessors возвращает статусы, из которых можно перейти в s.
func (s Status) Predecessors() []Status {
	return predecessors[s]
}

func CanTransition(from, to Status) bool {
	for _, p := range predecessors[to] {
		if p == from {
			return true
		}
	}
	return false
}

type ImageOrder struct {
	ID          int64
	UserID      int64
	AreaName    string
	Lat         float64
	Lon         float64
	ResolutionM float64
	Status      Status
	ImageURL    *string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// NewOrder — входные данные для создания заказа. Указатели позволяют
// отличить отсутствующее поле от нулевого значения.
type NewOrder struct {
	AreaName    string
	Lat         *float64
	Lon         *float64
	ResolutionM *float64
}
