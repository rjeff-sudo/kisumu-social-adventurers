.PHONY: css build test

css:
	npx --yes tailwindcss@3 -c tailwind.config.js -i internal/web/static/css/input.css -o internal/web/static/css/app.css --minify

build:
	go build ./...

test:
	go test ./...
