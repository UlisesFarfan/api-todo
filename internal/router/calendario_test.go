package router

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

type horarioT struct {
	ID    string `json:"_id"`
	Title string `json:"title"`
	Start string `json:"start"`
}
type calendarioT struct {
	Token  string     `json:"token"`
	Events []horarioT `json:"events"`
}

// bajarICS pide el enlace como Google Calendar: sin sesión.
func bajarICS(t *testing.T, srv *httptest.Server, token string) (int, string, string) {
	t.Helper()
	res, err := srv.Client().Get(srv.URL + "/api/calendar/" + token + ".ics")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Header.Get("Content-Type"), string(body)
}

func TestCalendario(t *testing.T) {
	srv := nuevaAPI(t)
	ana, beto := entrar(t, srv, "ana@mail.com"), entrar(t, srv, "beto@mail.com")
	p := func(metodo, ruta string, body any) resp { return pedir(t, srv, ana, metodo, ruta, body) }
	ev := func(titulo, desde, hasta string) map[string]string {
		return map[string]string{"title": titulo, "start": desde, "end": hasta}
	}

	var cal calendarioT
	p("GET", "/api/calendar", nil).quiero(t, 200, &cal)
	if cal.Token != "" || cal.Events == nil || len(cal.Events) != 0 {
		t.Fatalf("calendario nuevo: %+v", cal)
	}

	// Una guardia de 22 a 6 hora argentina, y un título largo con todo lo que hay que escapar.
	var guardia, largo horarioT
	titulo := `Taller; motos, fotos\ ` + strings.Repeat("ñandú ", 20) + "fin"
	p("POST", "/api/event", ev("Guardia", "2026-12-15T22:00:00-03:00", "2026-12-16T06:00:00-03:00")).quiero(t, 201, &guardia)
	p("POST", "/api/event", ev(titulo, "2026-12-14T12:00:00Z", "2026-12-14T20:00:00Z")).quiero(t, 201, &largo)

	p("POST", "/api/event", ev(" ", "2026-12-14T12:00:00Z", "2026-12-14T20:00:00Z")).quiero(t, 400, nil)
	p("POST", "/api/event", ev("x", "2026-12-14T12:00:00Z", "2026-12-14T12:00:00Z")).quiero(t, 400, nil)
	p("POST", "/api/event", ev("x", "2026-12-14T12:00:00Z", "2026-12-16T12:00:00Z")).quiero(t, 400, nil)
	p("POST", "/api/event", ev("x", "mañana", "pasado")).quiero(t, 400, nil)

	p("GET", "/api/calendar", nil).quiero(t, 200, &cal)
	if len(cal.Events) != 2 || cal.Events[0].ID != largo.ID {
		t.Fatalf("en orden de inicio: %+v", cal.Events)
	}

	var enlace calendarioT
	p("POST", "/api/calendar/link", nil).quiero(t, 200, &enlace)
	status, tipo, ics := bajarICS(t, srv, enlace.Token)
	if status != 200 || !strings.HasPrefix(tipo, "text/calendar") {
		t.Fatalf("ics: %d %s", status, tipo)
	}
	for _, l := range strings.Split(ics, "\r\n") {
		if len(l) > 75 || strings.Contains(l, "\n") || strings.ToValidUTF8(l, "") != l {
			t.Errorf("línea inválida: %q", l)
		}
	}
	junto := strings.ReplaceAll(ics, "\r\n ", "")
	for _, quiero := range []string{
		"DTSTART:20261216T010000Z\r\nDTEND:20261216T090000Z\r\nSUMMARY:Guardia\r\n",
		`SUMMARY:Taller\; motos\, fotos\\ ñandú`,
		"ñandú fin\r\n",
		"UID:" + guardia.ID + "@pizarra\r\n",
	} {
		if !strings.Contains(junto, quiero) {
			t.Errorf("falta %q en:\n%s", quiero, junto)
		}
	}

	// Beto no ve ni toca los horarios de Ana, y ella sí los cambia.
	cambio := ev("Guardia larga", "2026-12-15T22:00:00-03:00", "2026-12-16T08:00:00-03:00")
	cambio["_id"] = guardia.ID
	pedir(t, srv, beto, "PATCH", "/api/event", cambio).quiero(t, 404, nil)
	pedir(t, srv, beto, "DELETE", "/api/event/"+guardia.ID, nil).quiero(t, 200, nil)
	var deBeto calendarioT
	pedir(t, srv, beto, "GET", "/api/calendar", nil).quiero(t, 200, &deBeto)
	if deBeto.Token != "" || len(deBeto.Events) != 0 {
		t.Fatalf("beto ve: %+v", deBeto)
	}
	p("PATCH", "/api/event", cambio).quiero(t, 200, nil)
	p("DELETE", "/api/event/"+largo.ID, nil).quiero(t, 200, nil)
	if _, _, ics := bajarICS(t, srv, enlace.Token); !strings.Contains(ics, "Guardia larga") || strings.Count(ics, "BEGIN:VEVENT") != 1 {
		t.Fatalf("el enlace no refleja los cambios:\n%s", ics)
	}

	// Cambiar el enlace apaga el viejo; uno inventado no existe; sin sesión no hay horarios.
	viejo := enlace.Token
	p("POST", "/api/calendar/link", nil).quiero(t, 200, &enlace)
	if status, _, _ := bajarICS(t, srv, viejo); status != 404 {
		t.Fatalf("el enlace viejo responde %d", status)
	}
	if status, _, _ := bajarICS(t, srv, enlace.Token); status != 200 {
		t.Fatalf("el enlace nuevo responde %d", status)
	}
	if status, _, _ := bajarICS(t, srv, ""); status != 404 {
		t.Fatalf("sin token responde %d", status)
	}
	pedir(t, srv, "", "GET", "/api/calendar", nil).quiero(t, 401, nil)
	pedir(t, srv, "", "POST", "/api/calendar/link", nil).quiero(t, 401, nil)
	pedir(t, srv, "", "POST", "/api/event", cambio).quiero(t, 401, nil)
}
