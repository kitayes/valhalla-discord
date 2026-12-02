FROM python:3.11-slim

WORKDIR /app

# OpenCV headless needs libglib2.0 + libgomp for ONNXRuntime threads.
RUN apt-get update && apt-get install -y --no-install-recommends \
        libglib2.0-0 \
        libgomp1 \
    && rm -rf /var/lib/apt/lists/*

COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt

COPY . .

ENV HEROES_DIR=/app/assets/heroes
ENV OCR_PORT=8090

EXPOSE 8090

CMD ["uvicorn", "app:app", "--host", "0.0.0.0", "--port", "8090"]
