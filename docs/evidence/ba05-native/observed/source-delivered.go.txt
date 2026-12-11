package ledger

// InMonth reports whether a day belongs to the billing period [start, next).
func InMonth(day, start, next int) bool {
	return day >= start && day < next
}
