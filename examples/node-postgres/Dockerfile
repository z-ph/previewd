FROM node:24-alpine
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci --omit=dev
COPY server.js seed.js ./
USER node
CMD ["node", "server.js"]
