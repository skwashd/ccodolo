package logline

import "reflect"

// reflectStrings sets every string field of the struct that p points to, and
// returns how many it set.
func reflectStrings(p any, s string) int {
	v := reflect.ValueOf(p).Elem()
	n := 0
	for i := range v.NumField() {
		if f := v.Field(i); f.Kind() == reflect.String {
			f.SetString(s)
			n++
		}
	}
	return n
}
