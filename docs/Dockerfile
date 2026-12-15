FROM squidfunk/mkdocs-material:9.8.2@sha256:fd13d78a4b1da637405c0336c9f0a4e0594b59271df106bd9cd64cae56cd1f38

WORKDIR /docs
COPY docs/requirements.txt /docs/requirements.txt
RUN pip install --no-cache-dir -r /docs/requirements.txt

CMD ["serve", "--dev-addr=0.0.0.0:8000", "--livereload"]
