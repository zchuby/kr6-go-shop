// Сервер магазина DECOTA на чистом Go (КР-6): логин-пароль, полноценная
// корзина, способы оплаты и живые уведомления (SSE). Только стандартная
// библиотека — запускается `go run .` без интернета.

package main

import (
	"encoding/json"
	"fmt"
	"log"
	"io/ioutil"
	"net/http"
	"time"
)

const addr = ":8096"

var store = NewStore()

func main() {
	mux := http.NewServeMux()

	// Статика: фронт и фото товаров.
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.Dir("static"))))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		data, err := ioutil.ReadFile("index.html")
		if err != nil {
			http.Error(w, "index.html не найден", 500)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(data)
	})

	// Аутентификация: простой логин-пароль.
	mux.HandleFunc("/api/register", apiRegister)
	mux.HandleFunc("/api/login", apiLogin)
	mux.HandleFunc("/api/logout", apiLogout)
	mux.HandleFunc("/api/me", apiMe)

	// Каталог и полноценная корзина.
	mux.HandleFunc("/api/products", apiProducts)
	mux.HandleFunc("/api/cart", apiCart)
	mux.HandleFunc("/api/cart/add", apiCartAdd)
	mux.HandleFunc("/api/cart/set", apiCartSet)
	mux.HandleFunc("/api/cart/remove", apiCartRemove)
	mux.HandleFunc("/api/cart/promo", apiCartPromo)

	// Способы оплаты и заказы.
	mux.HandleFunc("/api/payments", apiPayments)
	mux.HandleFunc("/api/order", apiOrder)
	mux.HandleFunc("/api/orders", apiOrders)

	// Уведомления: список + живой поток Server-Sent Events.
	mux.HandleFunc("/api/notifications", apiNotifications)
	mux.HandleFunc("/api/notifications/read", apiNotificationsRead)
	mux.HandleFunc("/api/events", apiEvents)

	log.Printf("DECOTA Go-магазин слушает http://localhost%s", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}

// ---- вспомогательные ----

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func readBody(r *http.Request, v interface{}) error {
	defer r.Body.Close()
	return json.NewDecoder(r.Body).Decode(v)
}

func sessionFrom(r *http.Request) (*session, bool) {
	cookie, err := r.Cookie("decota_session")
	if err != nil {
		return nil, false
	}
	return store.Session(cookie.Value)
}

func setSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     "decota_session",
		Value:    token,
		Path:     "/",
		HttpOnly: true,
	})
}

// ---- аутентификация ----

func apiRegister(w http.ResponseWriter, r *http.Request) {
	var req struct{ Login, Password string }
	if r.Method != http.MethodPost || readBody(r, &req) != nil {
		writeJSON(w, 400, map[string]string{"error": "некорректный запрос"})
		return
	}
	token, err := store.Register(req.Login, req.Password)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	setSessionCookie(w, token)
	sess, _ := store.Session(token)
	store.Notify(sess, "success", "Добро пожаловать!", "Аккаунт "+req.Login+" создан. Промокод DECOTA10 дарит −10% на первый заказ.")
	writeJSON(w, 200, map[string]string{"login": req.Login})
}

func apiLogin(w http.ResponseWriter, r *http.Request) {
	var req struct{ Login, Password string }
	if r.Method != http.MethodPost || readBody(r, &req) != nil {
		writeJSON(w, 400, map[string]string{"error": "некорректный запрос"})
		return
	}
	token, ok := store.Login(req.Login, req.Password)
	if !ok {
		writeJSON(w, 401, map[string]string{"error": "неверный логин или пароль"})
		return
	}
	setSessionCookie(w, token)
	sess, _ := store.Session(token)
	store.Notify(sess, "info", "Вы вошли", "Здравствуйте, "+req.Login+"! Корзина ждёт вас.")
	writeJSON(w, 200, map[string]string{"login": req.Login})
}

func apiLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie("decota_session"); err == nil {
		store.DropSession(cookie.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: "decota_session", Value: "", Path: "/", MaxAge: -1})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func apiMe(w http.ResponseWriter, r *http.Request) {
	sess, ok := sessionFrom(r)
	if !ok {
		writeJSON(w, 401, map[string]string{"error": "не авторизован"})
		return
	}
	writeJSON(w, 200, map[string]string{"login": sess.Login})
}

// ---- каталог и корзина ----

func apiProducts(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, store.Products())
}

type cartResponse struct {
	Items    []CartItem `json:"items"`
	Total    int        `json:"total"`
	Discount int        `json:"discount"`
	Promo    string     `json:"promo"`
}

func cartPayload(sess *session) cartResponse {
	total, discount := store.CartTotal(sess)
	return cartResponse{Items: sess.Cart, Total: total, Discount: discount, Promo: sess.Promo}
}

func requireAuth(w http.ResponseWriter, r *http.Request) (*session, bool) {
	sess, ok := sessionFrom(r)
	if !ok {
		writeJSON(w, 401, map[string]string{"error": "сначала войдите в аккаунт"})
		return nil, false
	}
	return sess, true
}

func apiCart(w http.ResponseWriter, r *http.Request) {
	sess, ok := requireAuth(w, r)
	if !ok {
		return
	}
	writeJSON(w, 200, cartPayload(sess))
}

func apiCartAdd(w http.ResponseWriter, r *http.Request) {
	sess, ok := requireAuth(w, r)
	if !ok {
		return
	}
	var req struct {
		ID   int    `json:"id"`
		Size string `json:"size"`
		Qty  int    `json:"qty"`
	}
	if readBody(r, &req) != nil || req.Size == "" {
		req.Size = "S"
	}
	if req.Qty < 1 {
		req.Qty = 1
	}
	item, added := store.AddToCart(sess, req.ID, req.Size, req.Qty)
	if !added {
		writeJSON(w, 400, map[string]string{"error": "товар не найден"})
		return
	}
	store.Notify(sess, "success", "Добавлено в корзину", fmt.Sprintf("%s (размер %s) — теперь в корзине %d поз.", item.Title, item.Size, len(sess.Cart)))
	// Предупреждение о крупной покупке.
	if total, _ := store.CartTotal(sess); total > 15000 {
		store.Notify(sess, "warning", "Крупная покупка", fmt.Sprintf("В корзине уже %d ₽ — проверьте промокод DECOTA10 перед оплатой.", total))
	}
	writeJSON(w, 200, cartPayload(sess))
}

func apiCartSet(w http.ResponseWriter, r *http.Request) {
	sess, ok := requireAuth(w, r)
	if !ok {
		return
	}
	var req struct {
		ID   int    `json:"id"`
		Size string `json:"size"`
		Qty  int    `json:"qty"`
	}
	if readBody(r, &req) != nil {
		writeJSON(w, 400, map[string]string{"error": "некорректный запрос"})
		return
	}
	if !store.SetQuantity(sess, req.ID, req.Size, req.Qty) {
		writeJSON(w, 404, map[string]string{"error": "позиция не найдена"})
		return
	}
	total, _ := store.CartTotal(sess)
	store.Notify(sess, "info", "Корзина обновлена", fmt.Sprintf("Итого по корзине: %d ₽.", total))
	writeJSON(w, 200, cartPayload(sess))
}

func apiCartRemove(w http.ResponseWriter, r *http.Request) {
	sess, ok := requireAuth(w, r)
	if !ok {
		return
	}
	var req struct {
		ID   int    `json:"id"`
		Size string `json:"size"`
	}
	if readBody(r, &req) != nil {
		writeJSON(w, 400, map[string]string{"error": "некорректный запрос"})
		return
	}
	store.RemoveFromCart(sess, req.ID, req.Size)
	store.Notify(sess, "info", "Товар удалён", "Позиция убрана из корзины.")
	writeJSON(w, 200, cartPayload(sess))
}

func apiCartPromo(w http.ResponseWriter, r *http.Request) {
	sess, ok := requireAuth(w, r)
	if !ok {
		return
	}
	var req struct{ Code string }
	if readBody(r, &req) != nil {
		writeJSON(w, 400, map[string]string{"error": "некорректный запрос"})
		return
	}
	if req.Code == "DECOTA10" {
		sess.Promo = req.Code
		store.Notify(sess, "success", "Промокод применён", "DECOTA10: скидка 10% активна для этой корзины.")
		writeJSON(w, 200, cartPayload(sess))
		return
	}
	store.Notify(sess, "error", "Промокод не принят", "Код «"+req.Code+"» не существует. Попробуйте DECOTA10.")
	writeJSON(w, 400, map[string]string{"error": "неверный промокод"})
}

// ---- оплата и заказы ----

func apiPayments(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, []map[string]string{
		{"id": "card", "title": "Банковская карта", "hint": "Visa, MasterCard, Мир — списание сразу"},
		{"id": "sbp", "title": "СБП", "hint": "QR-код в приложении банка"},
		{"id": "cash", "title": "При получении", "hint": "Наличными или картой курьеру"},
		{"id": "installment", "title": "Рассрочка 4 платежа", "hint": "Без процентов, первый платёж сегодня"},
	})
}

func apiOrder(w http.ResponseWriter, r *http.Request) {
	sess, ok := requireAuth(w, r)
	if !ok {
		return
	}
	var req struct {
		Payment  string `json:"payment"`
		Address  string `json:"address"`
		Customer string `json:"customer"`
	}
	if readBody(r, &req) != nil {
		writeJSON(w, 400, map[string]string{"error": "некорректный запрос"})
		return
	}
	order, err := store.CreateOrder(sess, req.Payment, req.Address, req.Customer)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	// Уведомления под каждый способ оплаты — «куча разных».
	switch req.Payment {
	case "card":
		store.Notify(sess, "success", "Оплата прошла", fmt.Sprintf("С карты списано %d ₽. Заказ %s подтверждён.", order.Total, order.Number))
	case "sbp":
		store.Notify(sess, "info", "Счёт СБП выставлен", fmt.Sprintf("Отсканируйте QR в приложении банка — %d ₽.", order.Total))
	case "cash":
		store.Notify(sess, "info", "Заказ оформлен", fmt.Sprintf("Подготовьте %d ₽ при получении.", order.Total))
	case "installment":
		store.Notify(sess, "success", "Рассрочка одобрена", fmt.Sprintf("4 платежа по %d ₽. Первый — сегодня.", order.Total/4))
	}
	// Имитация склада: через 6 секунд «заказ собран».
	go func() {
		time.Sleep(6 * time.Second)
		store.Notify(sess, "info", "Заказ собран", order.Number+" передан курьеру. Примерька доступна при получении.")
	}()
	writeJSON(w, 200, order)
}

func apiOrders(w http.ResponseWriter, r *http.Request) {
	sess, ok := requireAuth(w, r)
	if !ok {
		return
	}
	writeJSON(w, 200, sess.Orders)
}

// ---- уведомления ----

func apiNotifications(w http.ResponseWriter, r *http.Request) {
	sess, ok := requireAuth(w, r)
	if !ok {
		writeJSON(w, 401, map[string]string{"error": "не авторизован"})
		return
	}
	writeJSON(w, 200, sess.Notifs)
}

func apiNotificationsRead(w http.ResponseWriter, r *http.Request) {
	sess, ok := requireAuth(w, r)
	if !ok {
		return
	}
	store.MarkAllRead(sess)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// apiEvents — живой поток уведомлений (Server-Sent Events).
func apiEvents(w http.ResponseWriter, r *http.Request) {
	sess, ok := requireAuth(w, r)
	if !ok {
		return
	}
	flusher, canFlush := w.(http.Flusher)
	if !canFlush {
		http.Error(w, "стриминг не поддерживается", 500)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	// Ping, чтобы соединение не закрывалось.
	fmt.Fprint(w, "event: ping\ndata: ok\n\n")
	flusher.Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case n := <-sess.Events:
			data, _ := json.Marshal(n)
			fmt.Fprintf(w, "event: notify\ndata: %s\n\n", data)
			flusher.Flush()
		}
	}
}
