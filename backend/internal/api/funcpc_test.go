package api

import (
	"net/http"
	"reflect"
)

func funcPC(h http.HandlerFunc) uintptr { return reflect.ValueOf(h).Pointer() }
