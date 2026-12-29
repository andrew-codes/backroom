# The outer shell of a clock test host: QEMU and the tools that build one VM.
# It exists so that nothing is installed on the computer that runs the check.
FROM debian:trixie-slim
RUN apt-get update \
  && apt-get install -y --no-install-recommends ca-certificates curl genisoimage openssh-client qemu-system-x86 qemu-utils \
  && rm -rf /var/lib/apt/lists/*
# ssh refuses a uid that has no account.
ARG uid=1000
RUN useradd --non-unique --create-home --uid "$uid" clock
