package main

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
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
func (q queryControls) applyFilters(db *gorm.DB) *gorm.DB {
	for _, filter := range q.Filters {
		db = db.Where(filter.Column+" "+filter.Operator+" ?", filter.Value)
	}
	return db
}
func (q queryControls) applyOrder(db *gorm.DB) *gorm.DB {
	for _, order := range q.Orders {
		db = db.Order(clause.OrderByColumn{Column: clause.Column{Name: order.Column}, Desc: order.Desc})
	}
	return db
}
