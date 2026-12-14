package handlers

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"api-todo/internal/base"
	"api-todo/internal/httputil"
	"api-todo/internal/middleware"
)

// Cada horario del calendario es una fila U#<email>/H#<id>. El enlace de
// suscripción son dos filas: U#<email>/CALENDARIO guarda el token, para volver a
// mostrarlo, y C#<token>/CALENDARIO dice de quién es.
// shortcut: se leen siempre todos los horarios del usuario; si se juntan miles, poner la fecha en sk y pedir por rango.
type horario struct {
	ID          string    `json:"_id"`
	Titulo      string    `json:"title"`
	Inicio      time.Time `json:"start"`
	Fin         time.Time `json:"end"`
	Actualizado time.Time `json:"update_at"`
}

type enlaceCalendario struct {
	Token string `json:"token"`
}

const maxTitulo = 200

var errHorarioNoEncontrado = errHTTP{http.StatusNotFound, "No encontramos ese horario. Recargá la página."}

func skHorario(id string) string { return "H#" + id }

func pkCalendario(token string) string { return "C#" + token }

// validar deja el título en un renglón y revisa que el horario tenga sentido.
func (x *horario) validar() error {
	x.Titulo = strings.Join(strings.Fields(x.Titulo), " ")
	if x.Titulo == "" || utf8.RuneCountInString(x.Titulo) > maxTitulo {
		return invalido("Escribí un título (hasta 200 letras).")
	}
	if dura := x.Fin.Sub(x.Inicio); x.Inicio.IsZero() || dura <= 0 || dura > 24*time.Hour {
		return invalido("El horario tiene que terminar después de empezar y durar hasta 24 horas.")
	}
	return nil
}

func (h *Handlers) horariosDe(r *http.Request, email string) ([]horario, error) {
	filas, err := h.base.Consultar(r.Context(), middleware.PKUsuario(email), skHorario(""))
	if err != nil {
		return nil, err
	}
	horarios := make([]horario, len(filas))
	for i, f := range filas {
		if err := json.Unmarshal(f.Datos, &horarios[i]); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(horarios, func(a, b horario) int { return a.Inicio.Compare(b.Inicio) })
	return horarios, nil
}

// leerEnlace devuelve el enlace del usuario; sin enlace todavía, Token es "".
func (h *Handlers) leerEnlace(r *http.Request, email string) (enlaceCalendario, base.Fila, error) {
	var e enlaceCalendario
	fila, existe, err := h.base.Leer(r.Context(), middleware.PKUsuario(email), "CALENDARIO")
	if err == nil && existe {
		err = json.Unmarshal(fila.Datos, &e)
	}
	return e, fila, err
}

// GET /api/calendar: los horarios del usuario y el token de su enlace.
func (h *Handlers) Calendario(w http.ResponseWriter, r *http.Request) {
	email := middleware.UsuarioDe(r.Context()).Email
	horarios, err := h.horariosDe(r, email)
	if err != nil {
		httputil.Interno(w, err)
		return
	}
	enlace, _, err := h.leerEnlace(r, email)
	if err != nil {
		httputil.Interno(w, err)
		return
	}
	httputil.JSON(w, http.StatusOK, "", map[string]any{"token": enlace.Token, "events": horarios})
}

// POST /api/calendar/link: crea el enlace de suscripción. Si ya había uno lo
// cambia, y el viejo deja de funcionar.
func (h *Handlers) CrearEnlace(w http.ResponseWriter, r *http.Request) {
	email := middleware.UsuarioDe(r.Context()).Email
	viejo, fila, err := h.leerEnlace(r, email)
	if err != nil {
		httputil.Interno(w, err)
		return
	}
	nuevo := enlaceCalendario{Token: rand.Text()}
	fila.PK, fila.SK = middleware.PKUsuario(email), "CALENDARIO"
	fila.Datos, _ = json.Marshal(nuevo)
	duenio, _ := json.Marshal(middleware.Sesion{Email: email})
	cambios := []base.Cambio{
		{Fila: fila},
		{Fila: base.Fila{PK: pkCalendario(nuevo.Token), SK: "CALENDARIO", Datos: duenio}},
	}
	if viejo.Token != "" {
		cambios = append(cambios, base.Cambio{Fila: base.Fila{PK: pkCalendario(viejo.Token), SK: "CALENDARIO"}, Borrar: true})
	}
	if err := h.base.Escribir(r.Context(), cambios...); err != nil {
		responderError(w, err)
		return
	}
	httputil.JSON(w, http.StatusOK, "Enlace listo.", nuevo)
}

// GET /api/calendar/{archivo}, con archivo = <token>.ics: lo que lee Google
// Calendar. No lleva sesión: quien tiene el enlace ve los horarios.
func (h *Handlers) Suscripcion(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutSuffix(r.PathValue("archivo"), ".ics")
	var duenio middleware.Sesion
	var fila base.Fila
	var err error
	if ok {
		fila, ok, err = h.base.Leer(r.Context(), pkCalendario(token), "CALENDARIO")
	}
	if err == nil && ok {
		err = json.Unmarshal(fila.Datos, &duenio)
	}
	if err == nil && !ok {
		err = errHTTP{http.StatusNotFound, "Ese enlace de calendario no existe o fue cambiado."}
	}
	if err != nil {
		responderError(w, err)
		return
	}
	horarios, err := h.horariosDe(r, duenio.Email)
	if err != nil {
		httputil.Interno(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
	w.Write([]byte(armarICS(horarios)))
}

// POST /api/event {title, start, end}
func (h *Handlers) CrearHorario(w http.ResponseWriter, r *http.Request) {
	var x horario
	if !httputil.LeerJSON(w, r, &x) {
		return
	}
	x.ID = rand.Text()
	h.guardarHorario(w, r, x, 0, http.StatusCreated)
}

// PATCH /api/event {_id, title, start, end}
func (h *Handlers) EditarHorario(w http.ResponseWriter, r *http.Request) {
	var x horario
	if !httputil.LeerJSON(w, r, &x) {
		return
	}
	fila, existe, err := h.base.Leer(r.Context(), middleware.PKUsuario(middleware.UsuarioDe(r.Context()).Email), skHorario(x.ID))
	if err == nil && !existe {
		err = errHorarioNoEncontrado
	}
	if err != nil {
		responderError(w, err)
		return
	}
	h.guardarHorario(w, r, x, fila.Version, http.StatusOK)
}

func (h *Handlers) guardarHorario(w http.ResponseWriter, r *http.Request, x horario, version int64, status int) {
	if err := x.validar(); err != nil {
		responderError(w, err)
		return
	}
	x.Actualizado = time.Now()
	datos, err := json.Marshal(x)
	if err == nil {
		pk := middleware.PKUsuario(middleware.UsuarioDe(r.Context()).Email)
		err = h.base.Escribir(r.Context(), base.Cambio{Fila: base.Fila{PK: pk, SK: skHorario(x.ID), Datos: datos, Version: version}})
	}
	if err != nil {
		responderError(w, err)
		return
	}
	httputil.JSON(w, status, "Horario guardado.", x)
}

// DELETE /api/event/{id}
func (h *Handlers) BorrarHorario(w http.ResponseWriter, r *http.Request) {
	pk := middleware.PKUsuario(middleware.UsuarioDe(r.Context()).Email)
	err := h.base.Escribir(r.Context(), base.Cambio{Fila: base.Fila{PK: pk, SK: skHorario(r.PathValue("id"))}, Borrar: true})
	if err != nil {
		responderError(w, err)
		return
	}
	httputil.JSON(w, http.StatusOK, "Horario borrado.", nil)
}

// ---------- iCalendar (RFC 5545) ----------

var escaparICS = strings.NewReplacer(`\`, `\\`, ";", `\;`, ",", `\,`)

func armarICS(horarios []horario) string {
	var b strings.Builder
	// Las líneas terminan en CRLF y tienen hasta 75 bytes; las largas siguen
	// abajo con un espacio adelante, sin partir una letra.
	linea := func(s string) {
		for largo := 75; len(s) > largo; largo = 74 {
			corte := largo
			for !utf8.RuneStart(s[corte]) {
				corte--
			}
			b.WriteString(s[:corte] + "\r\n ")
			s = s[corte:]
		}
		b.WriteString(s + "\r\n")
	}
	// en UTC, así no hay que describir la zona horaria
	utc := func(t time.Time) string { return t.UTC().Format("20060102T150405Z") }

	linea("BEGIN:VCALENDAR")
	linea("VERSION:2.0")
	linea("PRODID:-//Pizarra//Calendario de trabajo//ES")
	linea("X-WR-CALNAME:Pizarra: trabajo")
	for _, x := range horarios {
		linea("BEGIN:VEVENT")
		linea("UID:" + x.ID + "@pizarra")
		linea("DTSTAMP:" + utc(x.Actualizado))
		linea("DTSTART:" + utc(x.Inicio))
		linea("DTEND:" + utc(x.Fin))
		linea("SUMMARY:" + escaparICS.Replace(x.Titulo))
		linea("END:VEVENT")
	}
	linea("END:VCALENDAR")
	return b.String()
}
