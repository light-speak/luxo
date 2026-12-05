package contract

import (
	"errors"
	"math"
	"strconv"
	"strings"
)

var errQuery = errors.New("invalid benchmark query controls")

type Filter struct {
	Field    string `json:"field"`
	Operator string `json:"op"`
	Value    string `json:"value"`
}

type Sorter struct {
	Field string `json:"field"`
	Order string `json:"order"`
}

type ListRequest struct {
	Page     int      `json:"page"`
	PageSize int      `json:"pageSize"`
	Select   string   `json:"$select"`
	Filters  []Filter `json:"$filters"`
	Sorters  []Sorter `json:"$sorters"`
}

func (r *ListRequest) NormalizePage() error {
	if r.Page == 0 {
		r.Page = 1
	}
	if r.PageSize == 0 {
		r.PageSize = 20
	}
	if r.Page < 1 || r.PageSize < 1 || r.PageSize > 100 || r.Page-1 > math.MaxInt/r.PageSize {
		return errQuery
	}
	return nil
}

type Predicate struct {
	Column   string
	Operator string
	Value    any
}
type Order struct {
	Column string
	Desc   bool
}
type Controls struct {
	Filters []Predicate
	Orders  []Order
}

func PrepareQuery(r ListRequest) (Controls, error) {
	result := Controls{}
	for _, filter := range r.Filters {
		predicate, err := FilterCondition(filter)
		if err != nil {
			return result, err
		}
		result.Filters = append(result.Filters, predicate)
	}
	hasID := false
	for _, sorter := range r.Sorters {
		column := PostColumn(sorter.Field)
		order := strings.ToLower(sorter.Order)
		if column == "" || (order != "asc" && order != "desc") {
			return result, errQuery
		}
		result.Orders = append(result.Orders, Order{column, order == "desc"})
		hasID = hasID || sorter.Field == "id"
	}
	if !hasID {
		result.Orders = append(result.Orders, Order{Column: "id"})
	}
	return result, nil
}

func FilterCondition(f Filter) (Predicate, error) {
	result := Predicate{Column: PostColumn(f.Field)}
	if result.Column == "" {
		return result, errQuery
	}
	value, err := filterValue(f.Field, f.Value)
	if err != nil {
		return result, err
	}
	result.Value = value
	switch f.Operator {
	case "eq":
		result.Operator = "="
	case "ne":
		result.Operator = "<>"
	case "contains":
		text, ok := value.(string)
		if !ok {
			return result, errQuery
		}
		result.Operator, result.Value = "LIKE", "%"+text+"%"
	default:
		return result, errQuery
	}
	return result, nil
}

func filterValue(field, raw string) (any, error) {
	switch field {
	case "id", "views", "userId":
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil, errQuery
		}
		return value, nil
	case "published":
		if raw != "true" && raw != "false" {
			return nil, errQuery
		}
		return raw == "true", nil
	case "title", "slug", "content", "summary":
		return raw, nil
	}
	return nil, errQuery
}
