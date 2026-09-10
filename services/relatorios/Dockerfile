# Imagem minima: o binario e estatico e nao precisa de nada em volta. Nao ha
# shell, wget nem curl aqui de proposito -- por isso o healthcheck do
# docker-compose (task 14) chama o proprio binario com a flag -healthcheck em
# vez de um comando externo.
FROM scratch
COPY relatorios /relatorios
EXPOSE 8080
ENTRYPOINT ["/relatorios"]
