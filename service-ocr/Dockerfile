ARG PYTHON_IMAGE=python:3.12-slim@sha256:5b5fe805d367f8f5a359ded6ab2652b7f9a206453ee6ee789c0045ba6ec15016

FROM ${PYTHON_IMAGE}
# Security fixes released after the pinned base image: Debian packages, and
# pip (hash-pinned, like every other Python package).
RUN apt-get update && apt-get upgrade -y --no-install-recommends \
    && rm -rf /var/lib/apt/lists/* \
    && echo "pip==26.2 --hash=sha256:931c303696af6fa3417112103b1cad26890e5a07eccb5b99783700e33f2b8aad" > /tmp/pip.lock \
    && pip install --no-cache-dir --require-hashes -r /tmp/pip.lock && rm /tmp/pip.lock
# tesseract: the keyless "basic OCR" provider; poppler: rendering PDF pages
# for providers that only take images.
RUN apt-get update && apt-get install -y --no-install-recommends tesseract-ocr poppler-utils \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY requirements.lock .
# Every package pinned by hash: a tampered or substituted wheel fails here.
# Then pip goes (with the spare copy in ensurepip): nothing installs at run
# time, and its old bundled libraries are what scanners flag.
RUN pip install --no-cache-dir --require-hashes -r requirements.lock \
    && python -m pip uninstall -y -q pip && rm -rf /usr/local/lib/python3*/ensurepip
COPY main.py qualification.py ./
COPY worker ./worker
RUN useradd --uid 10001 --no-create-home --shell /usr/sbin/nologin worker
USER 10001:10001
ENV PYTHONUNBUFFERED=1 PYTHONDONTWRITEBYTECODE=1
ARG VERSION=dev
ENV APP_VERSION=${VERSION}
EXPOSE 8000
CMD ["uvicorn", "main:app", "--host", "0.0.0.0", "--port", "8000", "--no-server-header"]
