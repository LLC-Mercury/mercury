# Mercury Python sidecar: the optional runner for the flow step "Python".
# Build:  docker build -t mercury-python-sidecar sidecar/python
# Run:    docker run -d --name mercury-python --read-only --tmpfs /tmp:rw,noexec,nosuid,size=256m \
#           --cap-drop ALL --security-opt no-new-privileges --memory 1g --pids-limit 256 \
#           -e MERCURY_SIDECAR_TOKEN=<long random string> mercury-python-sidecar
# Then give Mercury MERCURY_PYTHON_SIDECAR_URL=http://<host>:8800 and the same token.
#
# Libraries (pandas, numpy, ...): add a line to install them below, or build
# your own image FROM this one. They are the sidecar's, not Mercury's.
FROM python:3.12-slim

ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 \
    MERCURY_SIDECAR_HOST=0.0.0.0 MERCURY_SIDECAR_PORT=8800
# RUN pip install --no-cache-dir pandas numpy

RUN useradd --system --uid 10001 --no-create-home --shell /usr/sbin/nologin sidecar
WORKDIR /app
COPY mercury_sidecar.py /app/mercury_sidecar.py

# Jobs write only to their own temporary folder (TMPDIR), so the root file
# system can be read-only as long as /tmp is a tmpfs, as in the command above.
USER 10001
EXPOSE 8800
HEALTHCHECK --interval=30s --timeout=3s --retries=3 \
  CMD python -c "import urllib.request,sys; sys.exit(0 if urllib.request.urlopen('http://127.0.0.1:8800/health', timeout=2).status == 200 else 1)"
CMD ["python", "/app/mercury_sidecar.py"]
