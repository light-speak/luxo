package main

import (
	"bench-ent/ent"
	"entgo.io/ent/dialect/sql"
	contract "luxo-benchmark-contract"
)

type Filter = contract.Filter
type Sorter = contract.Sorter
type ListRequest contract.ListRequest

func (r *ListRequest) normalizePage() error { return (*contract.ListRequest)(r).NormalizePage() }

type queryControls struct{ contract.Controls }

func prepareQuery(r ListRequest) (queryControls, error) {
	controls, err := contract.PrepareQuery(contract.ListRequest(r))
	return queryControls{controls}, err
}
func (q queryControls) applyFilters(query *ent.PostQuery) *ent.PostQuery {
	for _, filter := range q.Filters {
		query = query.Where(func(s *sql.Selector) {
			column := s.C(filter.Column)
			switch filter.Operator {
			case "=":
				s.Where(sql.EQ(column, filter.Value))
			case "<>":
				s.Where(sql.NEQ(column, filter.Value))
			case "LIKE":
				s.Where(sql.Like(column, filter.Value.(string)))
			}
		})
	}
	return query
}
func (q queryControls) applyOrder(query *ent.PostQuery) *ent.PostQuery {
	for _, order := range q.Orders {
		if order.Desc {
			query = query.Order(ent.Desc(order.Column))
		} else {
			query = query.Order(ent.Asc(order.Column))
		}
	}
	return query
}
