# Account sign-up website and admin API. Self-contained, only Docker needed, from this folder:
#   docker build -t forever-web .
# Stage 1 builds the Python dependencies into a virtual environment; stage 2 is the slim runtime with only that
# environment and the app (no pip, no build tools, no test files), running as a non-root user.

ARG PYTHON_VERSION=3.12

############################ dependencies ############################
FROM python:${PYTHON_VERSION}-slim AS deps
ENV PIP_DISABLE_PIP_VERSION_CHECK=1 PIP_NO_CACHE_DIR=1
RUN python -m venv /venv
COPY requirements.txt /tmp/requirements.txt
RUN /venv/bin/pip install -r /tmp/requirements.txt

############################ tests (docker build --target test .) ############################
FROM deps AS test
COPY requirements-test.txt /tmp/requirements-test.txt
RUN /venv/bin/pip install -r /tmp/requirements-test.txt
WORKDIR /srv
COPY app ./app
COPY tests ./tests
RUN /venv/bin/python -m pytest -q tests

############################ runtime ############################
FROM python:${PYTHON_VERSION}-slim
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 PATH=/venv/bin:$PATH
COPY --from=deps /venv /venv
WORKDIR /srv
COPY app ./app
RUN useradd -r -u 10001 web
USER web
EXPOSE 8000
HEALTHCHECK --interval=30s --timeout=3s CMD python -c "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8000/healthz', timeout=2)"
CMD ["uvicorn", "app.main:app", "--host", "0.0.0.0", "--port", "8000", "--no-proxy-headers"]
