ARG GPU_BACKEND=cuda

FROM nvidia/cuda:12.6.3-cudnn-devel-ubuntu24.04 AS whisper-builder-cuda

ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update && apt-get install -y --no-install-recommends \
    cmake ninja-build git ca-certificates \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /src
RUN git init /src/whisper.cpp && \
    cd /src/whisper.cpp && \
    git remote add origin https://github.com/ggml-org/whisper.cpp.git && \
    git fetch --depth 1 origin d1be6fde11ac6e0407606b4e42fe72d34add8037 && \
    git checkout FETCH_HEAD

COPY cmd/whisper-helper /src/whisper-helper

RUN mkdir -p /out && \
    cmake -S /src/whisper-helper -B /build -G Ninja \
      -DWHISPER_CPP_DIR=/src/whisper.cpp \
      -DCMAKE_BUILD_TYPE=Release \
      -DGGML_CUDA=ON \
      -DCMAKE_CUDA_ARCHITECTURES="75;86;89" \
      -DGGML_NATIVE=OFF && \
    cmake --build /build --target towncrier-whisper -j"$(nproc)" && \
    cp /build/towncrier-whisper /out/towncrier-whisper && \
    chmod 0755 /out/towncrier-whisper

FROM ubuntu:24.04 AS whisper-builder-cpu

ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update && apt-get install -y --no-install-recommends \
    cmake ninja-build git ca-certificates g++ \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /src
RUN git init /src/whisper.cpp && \
    cd /src/whisper.cpp && \
    git remote add origin https://github.com/ggml-org/whisper.cpp.git && \
    git fetch --depth 1 origin d1be6fde11ac6e0407606b4e42fe72d34add8037 && \
    git checkout FETCH_HEAD

COPY cmd/whisper-helper /src/whisper-helper

RUN mkdir -p /out && \
    cmake -S /src/whisper-helper -B /build -G Ninja \
      -DWHISPER_CPP_DIR=/src/whisper.cpp \
      -DCMAKE_BUILD_TYPE=Release \
      -DGGML_CUDA=OFF \
      -DGGML_NATIVE=OFF && \
    cmake --build /build --target towncrier-whisper -j"$(nproc)" && \
    cp /build/towncrier-whisper /out/towncrier-whisper && \
    chmod 0755 /out/towncrier-whisper

FROM whisper-builder-${GPU_BACKEND} AS whisper-builder

FROM golang:1.27-bookworm AS go-builder

RUN apt-get update && apt-get install -y --no-install-recommends \
    gcc g++ libc6-dev ca-certificates \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN mkdir -p /out && \
    CGO_ENABLED=1 GOOS=linux GOARCH=amd64 \
      go build -trimpath -ldflags="-s -w -extldflags '-Wl,-rpath,\$ORIGIN'" \
      -o /out/towncrier-worker ./cmd/towncrier-worker

FROM nvidia/cuda:12.9.1-cudnn-runtime-ubuntu24.04 AS runtime-cuda

ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates curl bzip2 libgomp1 \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /app

# Install sherpa-onnx + onnxruntime CUDA/cuDNN shared libraries matching sherpa-onnx-go v1.13.8.
RUN curl -fSL --retry 3 \
      https://github.com/k2-fsa/sherpa-onnx/releases/download/v1.13.8/sherpa-onnx-v1.13.8-cuda-12.x-cudnn-9.x-onnxruntime1.28.2-linux-x64-gpu.tar.bz2 \
      -o /tmp/sherpa-cuda.tar.bz2 && \
    mkdir -p /tmp/sherpa && \
    tar -xjf /tmp/sherpa-cuda.tar.bz2 -C /tmp/sherpa --wildcards '*/lib/*.so*' && \
    cp -a /tmp/sherpa/*/lib/*.so* /app/ && \
    rm -rf /tmp/sherpa /tmp/sherpa-cuda.tar.bz2

FROM ubuntu:24.04 AS runtime-cpu

ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates curl bzip2 libgomp1 \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /app

# Install sherpa-onnx + onnxruntime CPU shared libraries matching sherpa-onnx-go v1.13.8.
RUN curl -fSL --retry 3 \
      https://github.com/k2-fsa/sherpa-onnx/releases/download/v1.13.8/sherpa-onnx-v1.13.8-linux-x64-shared.tar.bz2 \
      -o /tmp/sherpa-cpu.tar.bz2 && \
    mkdir -p /tmp/sherpa && \
    tar -xjf /tmp/sherpa-cpu.tar.bz2 -C /tmp/sherpa --wildcards '*lib/*.so*' && \
    find /tmp/sherpa -type f,l -name '*.so*' -exec cp -a {} /app/ \; && \
    rm -rf /tmp/sherpa /tmp/sherpa-cpu.tar.bz2

FROM runtime-${GPU_BACKEND} AS runtime

COPY --from=go-builder /out/towncrier-worker /app/towncrier-worker
COPY --from=whisper-builder /out/towncrier-whisper /app/towncrier-whisper

ENV LD_LIBRARY_PATH=/app:/usr/local/cuda/lib64

VOLUME ["/models"]
EXPOSE 8770/tcp 8771/udp

ENTRYPOINT ["/app/towncrier-worker"]
CMD ["--listen", ":8770", "--discovery-port", "8771", "--model-dir", "/models/tts", "--stt-model-dir", "/models/stt", "--ollama-url", "http://127.0.0.1:11434", "--gpu"]
