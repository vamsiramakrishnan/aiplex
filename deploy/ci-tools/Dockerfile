FROM eclipse-temurin:25-jre-jammy@sha256:61902da0fe68cdaaf5f17c467b2caefad3fe5c82c8de7bc5a994b6d3cb32c9d0

ENV DEBIAN_FRONTEND=noninteractive \
    CLOUDSDK_CORE_DISABLE_PROMPTS=1 \
    PATH="/opt/google-cloud-sdk/bin:/usr/local/bin:${PATH}"

ARG GCLOUD_VERSION=592.0.0
ARG OPA_VERSION=v1.23.0
ARG OPA_SHA256=5a3fe2aee94c370a5cdf59acca2101e2a48ae17d2cf911d45f0af6cdd3fe4e6a

# The checksum check below pipes into sha256sum; fail the layer if any stage fails.
SHELL ["/bin/bash", "-o", "pipefail", "-c"]

RUN apt-get update && apt-get install -y --no-install-recommends \
        ca-certificates \
        curl \
        python3 \
    && rm -rf /var/lib/apt/lists/* \
    && curl --fail --silent --show-error --location \
        "https://dl.google.com/dl/cloudsdk/channels/rapid/downloads/google-cloud-cli-${GCLOUD_VERSION}-linux-x86_64.tar.gz" \
        -o /tmp/google-cloud-cli.tar.gz \
    && tar -xzf /tmp/google-cloud-cli.tar.gz -C /opt \
    && rm -f /tmp/google-cloud-cli.tar.gz \
    && /opt/google-cloud-sdk/bin/gcloud components install --quiet cloud-firestore-emulator \
    && rm -rf /opt/google-cloud-sdk/.install/.backup /root/.config/gcloud \
    && curl --fail --silent --show-error --location \
        "https://github.com/open-policy-agent/opa/releases/download/${OPA_VERSION}/opa_linux_amd64_static" \
        -o /usr/local/bin/opa \
    && echo "${OPA_SHA256}  /usr/local/bin/opa" | sha256sum --check \
    && chmod +x /usr/local/bin/opa
