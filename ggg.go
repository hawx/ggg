package main

import (
	"cmp"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"flag"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"hawx.me/code/ggg/handlers"
	"hawx.me/code/ggg/repos"
	"hawx.me/code/indieauth/v2"
	"hawx.me/code/mux"
	"hawx.me/code/route"
	"hawx.me/code/serve"
)

//go:embed web/static/filter.js web/static/highlight.js web/static/styles.css
var staticFS embed.FS

//go:embed web/template/*.gotmpl
var templateFS embed.FS

func main() {
	var (
		title  = flag.String("title", cmp.Or(os.Getenv("TITLE"), "ggg"), "")
		url    = flag.String("url", cmp.Or(os.Getenv("URL"), "http://localhost:8080"), "")
		me     = flag.String("me", os.Getenv("ME"), "")
		secret = flag.String("secret", os.Getenv("SECRET"), "")
		gitDir = flag.String("git-dir", cmp.Or(os.Getenv("GITDIR"), "./_git_repos"), "")
		dbPath = flag.String("db", cmp.Or(os.Getenv("DB"), "./db"), "")
		port   = flag.String("port", cmp.Or(os.Getenv("PORT"), "8080"), "Port to run on")
		socket = flag.String("socket", os.Getenv("SOCKET"), "")
	)
	flag.Parse()

	if p := os.Getenv("SECRETPATH"); p != "" {
		secretData, _ := os.ReadFile(p)
		*secret = string(secretData)
	}

	sessions, err := indieauth.NewSessions(*secret, &indieauth.Config{
		ClientID:    *url,
		RedirectURL: *url + "/-/callback",
	})
	if err != nil {
		log.Fatal(err)
	}

	staticRoot, _ := fs.Sub(staticFS, "web/static")

	hash := sha256.New()
	if err := fs.WalkDir(staticRoot, ".", func(path string, d fs.DirEntry, err error) error {
		if d.IsDir() {
			return nil
		}

		file, err := staticRoot.Open(path)
		if err != nil {
			return fmt.Errorf("open: %w", err)
		}
		defer file.Close()

		if _, err := io.Copy(hash, file); err != nil {
			return fmt.Errorf("copy: %w", err)
		}

		return nil
	}); err != nil {
		slog.Error("calculate hash", slog.Any("err", err))
	}

	staticHash := hex.EncodeToString(hash.Sum(nil))

	templates, err := template.New("").
		Funcs(template.FuncMap{
			"staticHash": func() string { return staticHash },
		}).
		ParseFS(templateFS, "web/template/*.gotmpl")
	if err != nil {
		log.Fatal("could not load templates:", err)
	}

	db := repos.Open(*dbPath, *gitDir)
	defer db.Close()

	choose := func(signedIn, signedOut http.Handler) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if _, ok := sessions.SignedIn(r); ok {
				signedIn.ServeHTTP(w, r)
			} else {
				signedOut.ServeHTTP(w, r)
			}
		}
	}

	shield := func(h http.Handler) http.Handler {
		return choose(h, http.NotFoundHandler())
	}

	list := handlers.List(db, *title, *url, templates)
	repo := handlers.Repo(db, *title, *url, choose, templates)

	route.Handle("/", mux.Method{"GET": choose(list.All, list.Public)})

	route.HandleFunc("/:name/*path", func(w http.ResponseWriter, r *http.Request) {
		vars := route.Vars(r)

		if strings.HasSuffix(vars["name"], ".git") {
			repo.Git.ServeHTTP(w, r)
			return
		}

		repo.Html.ServeHTTP(w, r)
	})

	route.Handle("/:name/edit", shield(handlers.Edit(db, *title, templates)))
	route.Handle("/:name/delete", shield(handlers.Delete(db)))

	route.Handle("/-/create", shield(handlers.Create(db, *title, templates)))

	route.HandleFunc("/-/sign-in", func(w http.ResponseWriter, r *http.Request) {
		if err := sessions.RedirectToSignIn(w, r, *me); err != nil {
			log.Println(err)
			http.Error(w, "", http.StatusInternalServerError)
		}
	})

	route.HandleFunc("/-/callback", func(w http.ResponseWriter, r *http.Request) {
		if err := sessions.Verify(w, r); err != nil {
			log.Println(err)
			http.Error(w, "", http.StatusInternalServerError)
			return
		}

		http.Redirect(w, r, "/", http.StatusFound)
	})

	route.HandleFunc("/-/sign-out", func(w http.ResponseWriter, r *http.Request) {
		if err := sessions.SignOut(w, r); err != nil {
			log.Println(err)
			http.Error(w, "", http.StatusInternalServerError)
			return
		}

		http.Redirect(w, r, "/", http.StatusFound)
	})

	route.Handle("/public/*path", immutable(http.StripPrefix("/public", http.FileServerFS(staticRoot))))

	serve.Serve(*port, *socket, route.Default)
}

func immutable(next http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		next.ServeHTTP(w, r)
	}
}
