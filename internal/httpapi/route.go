package httpapi

import (
	"net/http"
	"strings"
)

type routeKind int

const (
	routeHealth routeKind = iota + 1
	routeSubmit
	routeGet
	routeCancel
)

// route は解決した経路と、その経路が受け付ける唯一のメソッドを表す。
type route struct {
	kind   routeKind
	method string
	id     string
}

// resolveRoute はエスケープされたままのパスを完全一致で経路へ解決する。
// http.ServeMux のようなパスの簡約やリダイレクトを行わず、"%2F" を含む id や
// 末尾スラッシュ・空要素を持つパスは経路なしとする。id は十進数字だけを受け付け、
// 正規形かどうか（先頭ゼロ等）の判定と存在確認は依存先に委ねる。
func resolveRoute(path string) (route, bool) {
	switch path {
	case "/healthz":
		return route{kind: routeHealth, method: http.MethodGet}, true
	case "/jobs":
		return route{kind: routeSubmit, method: http.MethodPost}, true
	}

	rest, ok := strings.CutPrefix(path, "/jobs/")
	if !ok {
		return route{}, false
	}
	id, action, hasAction := strings.Cut(rest, "/")
	if !isDigits(id) {
		return route{}, false
	}
	switch {
	case !hasAction:
		return route{kind: routeGet, method: http.MethodGet, id: id}, true
	case action == "cancel":
		return route{kind: routeCancel, method: http.MethodPost, id: id}, true
	default:
		return route{}, false
	}
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
