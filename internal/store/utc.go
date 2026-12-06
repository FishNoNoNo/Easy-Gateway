package store

import (
	"reflect"
	"time"

	"gorm.io/gorm"
)

// registerUTC installs callbacks that normalise every time.Time to UTC before
// it is written. SQLite stores times as offset-bearing text, which sorts wrong
// across offsets; UTC at the boundary keeps text comparison correct and the
// other backends consistent.
func registerUTC(db *gorm.DB) error {
	if err := db.Callback().Create().Before("gorm:create").Register("egw:utc", utcCreate); err != nil {
		return err
	}
	return db.Callback().Update().Before("gorm:update").Register("egw:utc", utcUpdate)
}

func utcCreate(tx *gorm.DB) { normaliseValue(tx.Statement.ReflectValue) }
func utcUpdate(tx *gorm.DB) {
	normaliseValue(tx.Statement.ReflectValue)
	// Updates carries the values in Statement.Dest, which is not always
	// ReflectValue: a map[string]any, or a struct passed as Updates(&X{...})
	// while Model points at a different value. Normalise Dest as well.
	normaliseValue(reflect.ValueOf(tx.Statement.Dest))
}

// normaliseValue walks a struct, slice, or map and converts time values in
// place. Unexported fields are skipped (reflect cannot set them).
func normaliseValue(v reflect.Value) {
	switch v.Kind() {
	case reflect.Ptr, reflect.Interface:
		if v.IsNil() {
			return
		}
		normaliseValue(v.Elem())
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			normaliseValue(v.Index(i))
		}
	case reflect.Struct:
		if v.Type() == timeType {
			if v.CanSet() {
				v.Set(reflect.ValueOf(v.Interface().(time.Time).UTC()))
			}
			return
		}
		for i := 0; i < v.NumField(); i++ {
			f := v.Field(i)
			if f.CanSet() {
				normaliseValue(f)
			}
		}
	case reflect.Map:
		for _, k := range v.MapKeys() {
			mv := v.MapIndex(k)
			if mv.Kind() == reflect.Interface && !mv.IsNil() {
				mv = mv.Elem()
			}
			if mv.Kind() == reflect.Struct && mv.Type() == timeType {
				if t, ok := mv.Interface().(time.Time); ok {
					v.SetMapIndex(k, reflect.ValueOf(t.UTC()))
				}
			}
		}
	}
}

var timeType = reflect.TypeOf(time.Time{})
