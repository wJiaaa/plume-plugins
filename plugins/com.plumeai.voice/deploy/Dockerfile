FROM pytorch/pytorch:2.5.1-cuda12.4-cudnn9-runtime

ENV DEBIAN_FRONTEND=noninteractive \
    PYTHONUNBUFFERED=1 \
    PIP_NO_CACHE_DIR=1

RUN apt-get update && apt-get install -y --no-install-recommends \
    libsndfile1 \
    ffmpeg \
    curl \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /app

ARG PIP_INDEX_URL=https://pypi.org/simple
COPY server/requirements.txt /app/requirements.txt
RUN pip install --index-url "${PIP_INDEX_URL}" -r /app/requirements.txt

COPY server/stt_server.py /app/stt_server.py
COPY server/tts_server.py /app/tts_server.py

EXPOSE 8091 8092
