FROM scratch
COPY --chmod=0555 no-insta-bot /bot
USER 65532:65532
ENTRYPOINT ["/bot"]
