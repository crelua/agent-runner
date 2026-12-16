package httpapi

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"
)

// rejection は呼出元の検証で拒否した理由の HTTP 状態とエラーコードを表す。
type rejection struct {
	status int
	code   string
}

var (
	rejectForbidden    = rejection{status: http.StatusForbidden, code: codeForbidden}
	rejectUnauthorized = rejection{status: http.StatusUnauthorized, code: codeUnauthorized}
)

// checkCaller は宛先（Host）、ブラウザ由来（Origin）、資格情報（Authorization）を
// この順に検証する。Host・Origin の不一致は資格情報の正否を判定する前に 403 で拒否する。
func (a *API) checkCaller(r *http.Request) (rejection, bool) {
	// net/http は Host ヘッダの重複を要求の解析時に拒否し、絶対形式の要求 URI では
	// URI のホストを r.Host に設定する。ここでは実際に宛先とされたホストを照合する。
	if r.Host != a.addr {
		return rejectForbidden, false
	}
	if origins := r.Header.Values("Origin"); len(origins) > 1 || (len(origins) == 1 && origins[0] != a.origin) {
		return rejectForbidden, false
	}
	if !a.authorized(r.Header.Values("Authorization")) {
		return rejectUnauthorized, false
	}
	return rejection{}, true
}

// authorized は Authorization ヘッダが単一の Bearer 資格情報で、設定トークンと一致するかを返す。
// 照合は双方の SHA-256（固定長）を subtle.ConstantTimeCompare で比較し、秘密値の長さや
// 一致位置で処理時間が変わる短絡比較を避ける。
func (a *API) authorized(values []string) bool {
	if len(values) != 1 {
		return false
	}
	scheme, credential, found := strings.Cut(values[0], " ")
	// 認証スキーム名は大文字小文字を区別しない（RFC 9110 §11.1）。
	if !found || !strings.EqualFold(scheme, "Bearer") || credential == "" {
		return false
	}
	presented := sha256.Sum256([]byte(credential))
	return subtle.ConstantTimeCompare(presented[:], a.tokenDigest[:]) == 1
}

// reject は呼出元の検証で拒否した要求に応答する。要求本文は読まない。
//
// Connection: close を設定すると net/http は応答後に接続を閉じ、Keep-Alive で再利用しない。
// また応答ヘッダを書く前に未読の要求本文の読み捨て（ドレイン）を待たない。未認証の呼出元が
// 同じ接続で要求を重ねて接続を保持し続けることを防ぐ。なお net/http は接続を閉じる前に
// 未読本文を ReadTimeout を上限として読み捨てる。アプリ側からこのヘッダを付与するのは
// 本メソッドだけとし、認証済みの応答では Keep-Alive を維持する。
func (a *API) reject(w http.ResponseWriter, r *http.Request, rej rejection) {
	header := w.Header()
	header.Set("Connection", "close")
	if rej.status == http.StatusUnauthorized {
		header.Set("WWW-Authenticate", "Bearer")
	}
	a.writeError(w, r, rej.status, rej.code)
}
