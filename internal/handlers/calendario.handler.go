package handlers

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // Lambda puede no traer las zonas horarias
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
	ID     string    `json:"_id"`
	Titulo string    `json:"title"`
	Inicio time.Time `json:"start"`
	Fin    time.Time `json:"end"`
	// Repite: "" (una sola vez), "daily", "weekly" (los Dias, 0 es domingo) o
	// "monthly" (el mismo número de día). Inicio y Fin son los de la primera vez.
	Repite string `json:"repeat,omitempty"`
	Dias   []int  `json:"days,omitempty"`
	// Zona ("America/Argentina/Buenos_Aires") dice a qué hora y qué día se repite.
	Zona        string    `json:"tz,omitempty"`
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
	return x.validarRepeticion()
}

func (x *horario) validarRepeticion() error {
	if x.Repite != "weekly" {
		x.Dias = nil
	}
	if x.Repite == "" {
		x.Zona = ""
		return nil
	}
	if !slices.Contains([]string{"daily", "weekly", "monthly"}, x.Repite) {
		return invalido("Elegí si se repite por día, por semana o por mes.")
	}
	zona, err := time.LoadLocation(x.Zona)
	// "" y "Local" cargan, pero no dicen en qué zona está el usuario
	if err != nil || x.Zona == "" || x.Zona == "Local" {
		return invalido("No reconocimos tu zona horaria.")
	}
	if x.Repite == "weekly" {
		slices.Sort(x.Dias)
		x.Dias = slices.Compact(x.Dias)
		if len(x.Dias) == 0 || x.Dias[0] < 0 || x.Dias[len(x.Dias)-1] > 6 {
			return invalido("Elegí qué días de la semana se repite.")
		}
		// si no, Google muestra la primera vez como un día de más
		if !slices.Contains(x.Dias, int(x.Inicio.In(zona).Weekday())) {
			return invalido("El horario tiene que empezar en uno de los días en que se repite.")
		}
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

// POST /api/event {title, start, end, repeat, days, tz}
func (h *Handlers) CrearHorario(w http.ResponseWriter, r *http.Request) {
	var x horario
	if !httputil.LeerJSON(w, r, &x) {
		return
	}
	x.ID = rand.Text()
	h.guardarHorario(w, r, x, 0, http.StatusCreated)
}

// PATCH /api/event {_id, ...}: reemplaza el horario, con todas sus repeticiones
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

var diasICS = [7]string{"SU", "MO", "TU", "WE", "TH", "FR", "SA"}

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
	utc := func(t time.Time) string { return t.UTC().Format("20060102T150405Z") }
	// Uno solo va en UTC. Si se repite va en su zona: de noche el día en UTC es otro.
	// shortcut: la zona va solo por nombre, sin VTIMEZONE; Google la entiende, si hace falta Outlook hay que agregarlo.
	momento := func(x horario, t time.Time) string {
		zona, err := time.LoadLocation(x.Zona)
		if x.Repite == "" || err != nil {
			return ":" + utc(t)
		}
		return ";TZID=" + x.Zona + ":" + t.In(zona).Format("20060102T150405")
	}

	linea("BEGIN:VCALENDAR")
	linea("VERSION:2.0")
	linea("PRODID:-//Pizarra//Calendario de trabajo//ES")
	linea("X-WR-CALNAME:Pizarra: trabajo")
	for _, x := range horarios {
		linea("BEGIN:VEVENT")
		linea("UID:" + x.ID + "@pizarra")
		linea("DTSTAMP:" + utc(x.Actualizado))
		linea("DTSTART" + momento(x, x.Inicio))
		linea("DTEND" + momento(x, x.Fin))
		if x.Repite != "" {
			regla := "RRULE:FREQ=" + strings.ToUpper(x.Repite)
			for i, d := range x.Dias {
				if i == 0 {
					regla += ";BYDAY="
				} else {
					regla += ","
				}
				regla += diasICS[d]
			}
			linea(regla)
		}
		linea("SUMMARY:" + escaparICS.Replace(x.Titulo))
		linea("END:VEVENT")
	}
	linea("END:VCALENDAR")
	return b.String()
}
