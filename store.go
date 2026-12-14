// Хранилище магазина DECOTA на чистом Go (КР-6).
// Пользователи, сессии, корзины, заказы и уведомления — в памяти.
// Пароли солятся и хэшируются SHA-256 (учебный проект, без внешних зависимостей).

package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"
	"time"
)

// Product — товар каталога.
type Product struct {
	ID       int      `json:"id"`
	Title    string   `json:"title"`
	Vendor   string   `json:"vendor"`
	Category string   `json:"category"`
	Price    int      `json:"price"`
	OldPrice int      `json:"oldPrice,omitempty"`
	Sizes    []string `json:"sizes"`
	Image    string   `json:"image"`
}

// CartItem — позиция корзины (товар + размер).
type CartItem struct {
	ID       int    `json:"id"`
	Title    string `json:"title"`
	Size     string `json:"size"`
	Price    int    `json:"price"`
	Quantity int    `json:"quantity"`
}

// Order — оформленный заказ.
type Order struct {
	Number     string     `json:"number"`
	CreatedAt  time.Time  `json:"createdAt"`
	Items      []CartItem `json:"items"`
	Total      int        `json:"total"`
	Payment    string     `json:"payment"`
	Status     string     `json:"status"`
	Address    string     `json:"address"`
	Customer   string     `json:"customer"`
}

// Notification — уведомление пользователя.
type Notification struct {
	ID      int       `json:"id"`
	Type    string    `json:"type"` // success | info | warning | error
	Title   string    `json:"title"`
	Text    string    `json:"text"`
	Created time.Time `json:"created"`
	Read    bool      `json:"read"`
}

// session — сессия пользователя: корзина, промокод, подписка на события.
type session struct {
	Token       string
	Login       string
	Cart        []CartItem
	Promo       string
	Orders      []Order
	Notifs      []Notification
	LastNotifID int
	Events      chan Notification // канал для SSE
}

// Store — потокобезопасное хранилище.
type Store struct {
	mu       sync.RWMutex
	users    map[string]string      // login → sha256(salt:password)
	salts    map[string]string      // login → salt
	sessions map[string]*session    // token → сессия
	products []Product
	notifSeq int
}

func NewStore() *Store {
	return &Store{
		users:    make(map[string]string),
		salts:    make(map[string]string),
		sessions: make(map[string]*session),
		products: catalog(),
	}
}

// Products возвращает каталог.
func (s *Store) Products() []Product {
	return s.products
}

// ProductByID ищет товар по id.
func (s *Store) ProductByID(id int) (Product, bool) {
	for _, p := range s.products {
		if p.ID == id {
			return p, true
		}
	}
	return Product{}, false
}

func hashPassword(salt, password string) string {
	sum := sha256.Sum256([]byte(salt + ":" + password))
	return hex.EncodeToString(sum[:])
}

func randomToken() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// Register создаёт пользователя и сразу открывает сессию.
func (s *Store) Register(login, password string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(login) < 3 {
		return "", fmt.Errorf("логин короче 3 символов")
	}
	if len(password) < 4 {
		return "", fmt.Errorf("пароль короче 4 символов")
	}
	if _, exists := s.users[login]; exists {
		return "", fmt.Errorf("такой логин уже занят")
	}
	salt := randomToken()
	s.salts[login] = salt
	s.users[login] = hashPassword(salt, password)
	tok := s.newSessionLocked(login)
	return tok, nil
}

// Login проверяет пароль и открывает сессию.
func (s *Store) Login(login, password string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	salt, ok := s.salts[login]
	if !ok || s.users[login] != hashPassword(salt, password) {
		return "", false
	}
	return s.newSessionLocked(login), true
}

// newSessionLocked создаёт сессию (вызывать под mutex).
func (s *Store) newSessionLocked(login string) string {
	tok := randomToken()
	s.sessions[tok] = &session{
		Token:  tok,
		Login:  login,
		Events: make(chan Notification, 64),
	}
	return tok
}

// Session возвращает сессию по токену.
func (s *Store) Session(token string) (*session, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sess, ok := s.sessions[token]
	return sess, ok
}

// DropSession закрывает сессию (logout).
func (s *Store) DropSession(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess, ok := s.sessions[token]; ok {
		close(sess.Events)
		delete(s.sessions, token)
	}
}

// AddToCart добавляет товар с размером или увеличивает количество.
func (s *Store) AddToCart(sess *session, productID int, size string, qty int) (CartItem, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.ProductByID(productID)
	if !ok || qty < 1 {
		return CartItem{}, false
	}
	for i, item := range sess.Cart {
		if item.ID == productID && item.Size == size {
			sess.Cart[i].Quantity += qty
			return sess.Cart[i], true
		}
	}
	item := CartItem{ID: p.ID, Title: p.Title, Size: size, Price: p.Price, Quantity: qty}
	sess.Cart = append(sess.Cart, item)
	return item, true
}

// SetQuantity обновляет количество позиции (0 — удаляет).
func (s *Store) SetQuantity(sess *session, productID int, size string, qty int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, item := range sess.Cart {
		if item.ID == productID && item.Size == size {
			if qty <= 0 {
				sess.Cart = append(sess.Cart[:i], sess.Cart[i+1:]...)
			} else {
				sess.Cart[i].Quantity = qty
			}
			return true
		}
	}
	return false
}

// RemoveFromCart удаляет позицию.
func (s *Store) RemoveFromCart(sess *session, productID int, size string) bool {
	return s.SetQuantity(sess, productID, size, 0)
}

// ClearCart опустошает корзину.
func (s *Store) ClearCart(sess *session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess.Cart = nil
	sess.Promo = ""
}

// CartTotal считает итог с учётом промокода DECOTA10 (−10%).
func (s *Store) CartTotal(sess *session) (total, discount int) {
	for _, item := range sess.Cart {
		total += item.Price * item.Quantity
	}
	if sess.Promo == "DECOTA10" {
		discount = total / 10
		total -= discount
	}
	return
}

// CreateOrder оформляет заказ с выбранным способом оплаты.
func (s *Store) CreateOrder(sess *session, payment, address, customer string) (Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(sess.Cart) == 0 {
		return Order{}, fmt.Errorf("корзина пуста")
	}
	total, _ := s.CartTotalLocked(sess)
	status := map[string]string{
		"card":         "Оплачено картой",
		"sbp":          "Счёт СБП выставлен, ожидает оплаты",
		"cash":         "Оплата при получении",
		"installment":  "Рассрочка одобрена",
	}[payment]
	if status == "" {
		return Order{}, fmt.Errorf("неизвестный способ оплаты")
	}
	order := Order{
		Number:    fmt.Sprintf("D-%d", time.Now().Unix()%1000000),
		CreatedAt: time.Now(),
		Items:     append([]CartItem(nil), sess.Cart...),
		Total:     total,
		Payment:   payment,
		Status:    status,
		Address:   address,
		Customer:  customer,
	}
	sess.Orders = append([]Order{order}, sess.Orders...)
	sess.Cart = nil
	sess.Promo = ""
	return order, nil
}

// CartTotalLocked — вариант под уже взятым mutex.
func (s *Store) CartTotalLocked(sess *session) (int, int) {
	total := 0
	for _, item := range sess.Cart {
		total += item.Price * item.Quantity
	}
	discount := 0
	if sess.Promo == "DECOTA10" {
		discount = total / 10
		total -= discount
	}
	return total, discount
}

// Notify добавляет уведомление и рассылает его в SSE-каналы сессии.
func (s *Store) Notify(sess *session, typ, title, text string) Notification {
	s.mu.Lock()
	s.notifSeq++
	n := Notification{
		ID:      s.notifSeq,
		Type:    typ,
		Title:   title,
		Text:    text,
		Created: time.Now(),
	}
	sess.Notifs = append([]Notification{n}, sess.Notifs...)
	if len(sess.Notifs) > 50 {
		sess.Notifs = sess.Notifs[:50]
	}
	// SSE-канал: не блокируем, если подписчик не читает.
	select {
	case sess.Events <- n:
	default:
	}
	s.mu.Unlock()
	return n
}

// MarkAllRead помечает уведомления прочитанными.
func (s *Store) MarkAllRead(sess *session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range sess.Notifs {
		sess.Notifs[i].Read = true
	}
}

// catalog — 12 моделей DECOTA (как в КР-4/КР-5).
func catalog() []Product {
	sizes := []string{"XS", "S", "M", "L"}
	return []Product{
		{ID: 1, Title: "Кардиган пушистый на пуговицах", Vendor: "КардиганПушистыйШоколад", Category: "Кардиганы", Price: 4660, OldPrice: 8470, Sizes: sizes, Image: "/static/img/p1.webp"},
		{ID: 2, Title: "Кардиган пушистый на пуговицах", Vendor: "КардиганПушистыйМолочный", Category: "Кардиганы", Price: 4660, OldPrice: 8470, Sizes: sizes, Image: "/static/img/p2.webp"},
		{ID: 3, Title: "Свитер с воротником-стойкой", Vendor: "СвитерСтойкаБежевый", Category: "Свитеры", Price: 5170, Sizes: sizes, Image: "/static/img/p3.webp"},
		{ID: 4, Title: "Свитер объёмный с фактурной вязкой", Vendor: "СвитерФактураСерый", Category: "Свитеры", Price: 5620, OldPrice: 7200, Sizes: sizes, Image: "/static/img/p4.webp"},
		{ID: 5, Title: "Топ-корсет на косточках", Vendor: "ТопКорсетЧёрный", Category: "Топы", Price: 3280, Sizes: sizes, Image: "/static/img/p5.webp"},
		{ID: 6, Title: "Топ на тонких бретелях", Vendor: "ТопБретелиМолочный", Category: "Топы", Price: 2140, Sizes: sizes, Image: "/static/img/p6.webp"},
		{ID: 7, Title: "Платье-комбинация на бретелях", Vendor: "ПлатьеКомбинацияБордо", Category: "Платья", Price: 4930, Sizes: sizes, Image: "/static/img/p7.webp"},
		{ID: 8, Title: "Платье силуэта капля", Vendor: "ПлатьеКапляБордо", Category: "Платья", Price: 6440, OldPrice: 8100, Sizes: sizes, Image: "/static/img/p8.webp"},
		{ID: 9, Title: "Юбка-карандаш с разрезом", Vendor: "ЮбкаКарандашЧёрная", Category: "Юбки", Price: 3820, Sizes: sizes, Image: "/static/img/p9.webp"},
		{ID: 10, Title: "Бомбер на резинке", Vendor: "БомберШоколад", Category: "Бомберы", Price: 6990, Sizes: sizes, Image: "/static/img/p10.webp"},
		{ID: 11, Title: "Костюм жакет + юбка", Vendor: "КостюмЖакетМолочный", Category: "Костюмы", Price: 9480, OldPrice: 12400, Sizes: sizes, Image: "/static/img/p11.webp"},
		{ID: 12, Title: "Костюм спортивный на флисе", Vendor: "КостюмСпортСерый", Category: "Костюмы", Price: 7890, Sizes: sizes, Image: "/static/img/p12.webp"},
	}
}
