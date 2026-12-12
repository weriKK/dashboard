all: build

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

build: test
	docker build -t dashboard-backend-img .

run: build
	mkdir -p data
	docker run -d --rm --name=dashboard-backend -p 8080:8080 -v $(PWD)/config.yaml:/home/config.yaml -v $(PWD)/data:/home/data dashboard-backend-img

runshell: build
	mkdir -p data
	docker run -it --rm --name=dashboard-backend -p 8080:8080 -v $(PWD)/config.yaml:/home/config.yaml -v $(PWD)/data:/home/data dashboard-backend-img /bin/sh
