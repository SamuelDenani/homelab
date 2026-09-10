# Imagem minima: o binario e estatico e nao precisa de nada em volta. Buildada
# no Mac com buildx --platform linux/arm64 e empurrada para o registry — nunca
# no Pi, onde o cartao SD faria um build levar dezenas de minutos.
FROM scratch
COPY portal /portal
EXPOSE 8080
ENTRYPOINT ["/portal"]
