package commands

import "time"

func validMonthDay(value string) bool {
	if len(value) != len("01-02") {
		return false
	}
	date, err := time.Parse("2006-01-02", "2000-"+value)
	return err == nil && date.Format("01-02") == value
}
